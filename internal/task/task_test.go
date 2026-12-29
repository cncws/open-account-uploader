package task

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestProjectsAndModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/open-account/fs/projects":
			_, _ = w.Write([]byte(`[{"path":"1844","model":"p/m1","thinking":"high","extras":{}},{"path":"p2","model":null,"thinking":null,"extras":{}}]`))
		case "/open-account/llm/models":
			_, _ = w.Write([]byte(`{"providers":["p"],"models":[{"id":"p/m1","model":"m1","provider":"p","name":"M1"},{"id":"p/m2","model":"m2","provider":"p","name":"M2"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL+"/open-account", "sk_test", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	projects, err := c.Projects(context.Background())
	if err != nil || len(projects) != 2 || projects[0].Path != "1844" || projects[0].Model != "p/m1" || projects[0].Thinking != "high" || projects[1].Model != "" {
		t.Fatalf("projects = %+v, %v", projects, err)
	}
	models, err := c.Models(context.Background())
	if err != nil || strings.Join(models, ",") != "p/m1,p/m2" {
		t.Fatalf("models = %v, %v", models, err)
	}
}

func TestCreateOncePayload(t *testing.T) {
	var got map[string]any
	var method, path, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, auth = r.Method, r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"41","title":"t"}`))
	}))
	defer srv.Close()
	c, err := New(srv.URL+"/open-account/", "sk_test", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 29, 7, 30, 0, 0, time.UTC)
	id, err := c.CreateOnce(context.Background(), "1844", Title("1844"), BuildPrompt("1844", "012345"), "p/m1", "high", now)
	if err != nil || id != "41" {
		t.Fatalf("id = %q, err = %v", id, err)
	}
	if method != http.MethodPost || path != "/open-account/tasks" || auth != "Bearer sk_test" {
		t.Fatalf("request = %s %s auth=%q", method, path, auth)
	}
	want := map[string]any{
		"workspace": "1844", "title": "处理开户文件 - 1844", "prompt": "处理文件夹 1844 中的开户文件，处理完成后通过咚咚通知用户工号 012345。",
		"model": "p/m1", "thinking_level": "high", "schedule_kind": "once", "run_at": "2026-12-29T07:30:00Z", "timezone": "Asia/Shanghai", "enabled": true,
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("payload[%s] = %#v, want %#v; payload=%v", k, got[k], v, got)
		}
	}
	// 无 thinking 时省略字段
	got = nil
	if _, err := c.CreateOnce(context.Background(), "1844", "t", "p", "p/m1", "", now); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["thinking_level"]; ok {
		t.Fatalf("thinking_level should be omitted: %v", got)
	}
}

func TestCreateOnceErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tasks":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"detail":"项目未登记或目录不在盘"}`))
		case "/drop/tasks":
			hj := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL, "sk_test", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateOnce(context.Background(), "1844", "t", "p", "m", "", time.Now()); err == nil || !strings.Contains(err.Error(), "项目未登记") {
		t.Fatalf("bad response err = %v", err)
	}
	if _, err := c.CreateOnce(context.Background(), "", "t", "p", "m", "", time.Now()); err == nil {
		t.Fatal("empty workspace accepted")
	}
	c2, _ := New(srv.URL+"/drop/", "sk_test", srv.Client())
	if _, err := c2.CreateOnce(context.Background(), "1844", "t", "p", "m", "", time.Now()); err == nil || !strings.Contains(err.Error(), "未确认") {
		t.Fatalf("network err = %v", err)
	}
}
