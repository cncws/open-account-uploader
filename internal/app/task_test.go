package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cncws/open-account-uploader/internal/auth"
	"github.com/cncws/open-account-uploader/internal/config"
	"github.com/cncws/open-account-uploader/internal/ledger"
)

func waitLogContains(t *testing.T, logDir string, wants ...string) {
	t.Helper()
	path := filepath.Join(logDir, "app-"+time.Now().Format("20060102")+".jsonl")
	deadline := time.Now().Add(2 * time.Second)
	for {
		raw, _ := os.ReadFile(path)
		logs := string(raw)
		ok := true
		for _, want := range wants {
			if !strings.Contains(logs, want) {
				ok = false
				break
			}
		}
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("logs missing %v: %s", wants, logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestTaskBatchMergesSameWorkspace(t *testing.T) {
	a := newTestApp(t)
	oldDelay := taskBatchDelay
	taskBatchDelay = 100 * time.Millisecond
	t.Cleanup(func() { taskBatchDelay = oldDelay })
	if !a.updateConfig(func(c *config.Config) { c.DongdongUserID = "012345" }) {
		t.Fatal("save employee id failed")
	}
	var mu sync.Mutex
	calls := map[string]int{}
	a.taskCreator = func(ctx context.Context, workspace, employeeID string) (string, error) {
		mu.Lock()
		calls[workspace+"|"+employeeID]++
		mu.Unlock()
		return "7", nil
	}
	a.queueTaskBatch(ledger.Record{Workspace: "1844", RuleName: "r1"})
	time.Sleep(40 * time.Millisecond)
	a.queueTaskBatch(ledger.Record{Workspace: "1844", RuleName: "r2"})
	a.queueTaskBatch(ledger.Record{Workspace: "1844", RuleName: "r1"})
	a.queueTaskBatch(ledger.Record{Workspace: "p2", RuleName: "r3"})
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	if len(calls) != 0 {
		t.Fatalf("flushed early: %v", calls)
	}
	mu.Unlock()
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		got := calls["1844|012345"] + calls["p2|012345"]
		mu.Unlock()
		if got >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("task batches not flushed: %v", calls)
		}
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls["1844|012345"] != 1 || calls["p2|012345"] != 1 {
		t.Fatalf("calls = %v", calls)
	}
	waitLogContains(t, a.logDir, `"files":3`, `"files":1`, `"task_id":"7"`)
}

func TestTaskBatchRequiresEmployeeID(t *testing.T) {
	a := newTestApp(t)
	oldDelay := taskBatchDelay
	taskBatchDelay = 20 * time.Millisecond
	t.Cleanup(func() { taskBatchDelay = oldDelay })
	called := false
	a.taskCreator = func(ctx context.Context, workspace, employeeID string) (string, error) {
		called = true
		return "1", nil
	}
	a.queueTaskBatch(ledger.Record{Workspace: "1844", RuleName: "r1"})
	time.Sleep(80 * time.Millisecond)
	if called {
		t.Fatal("task created without employee id")
	}
	waitLogContains(t, a.logDir, "task_create_failed", "6 位咚咚工号")
}

func TestCreateProcessingTaskUsesProjectDefaultsAndFallback(t *testing.T) {
	token := "sk_" + strings.Repeat("a", 43)
	var mu sync.Mutex
	projectsJSON := `[{"path":"1844","model":"p/m1","thinking":"high"}]`
	var last map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/open-account/fs/projects":
			mu.Lock()
			body := projectsJSON
			mu.Unlock()
			_, _ = w.Write([]byte(body))
		case "/open-account/llm/models":
			_, _ = w.Write([]byte(`{"models":[{"id":"p/first"},{"id":"p/second"}]}`))
		case "/open-account/tasks":
			var payload map[string]any
			_ = json.NewDecoder(r.Body).Decode(&payload)
			mu.Lock()
			last = payload
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"88"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	base := srv.URL + "/open-account"
	store := memStore{}
	sum := sha256.Sum256([]byte(base + "/"))
	cred, _ := json.Marshal(auth.Credential{BaseURL: base + "/", Token: token, Subject: "user:1"})
	store["auth:"+hex.EncodeToString(sum[:8])] = string(cred)
	a, err := newApp(Options{DataDir: t.TempDir(), Store: store, HTTPClient: srv.Client(), OpenBrowser: func(string) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	if !a.updateConfig(func(c *config.Config) { c.BaseURL = base; c.DongdongUserID = "012345" }) {
		t.Fatal("save config failed")
	}
	id, err := a.createProcessingTask(context.Background(), "1844", "012345")
	if err != nil || id != "88" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	mu.Lock()
	if last["model"] != "p/m1" || last["thinking_level"] != "high" || last["workspace"] != "1844" ||
		last["prompt"] != "处理文件夹 1844 中的开户文件，处理完成后通过咚咚通知用户工号 012345。" || last["schedule_kind"] != "once" {
		t.Fatalf("payload = %v", last)
	}
	projectsJSON = `[{"path":"1844","model":null,"thinking":null}]`
	mu.Unlock()
	if _, err := a.createProcessingTask(context.Background(), "1844", "012345"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if last["model"] != "p/first" {
		t.Fatalf("fallback model = %v", last["model"])
	}
	if _, ok := last["thinking_level"]; ok {
		t.Fatalf("fallback thinking should be omitted: %v", last)
	}
	mu.Unlock()
	if _, err := a.createProcessingTask(context.Background(), "missing", "012345"); err == nil || !strings.Contains(err.Error(), "项目未登记") {
		t.Fatalf("missing project err = %v", err)
	}
}
