package pipeline

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cncws/open-account-uploader/internal/config"
	"github.com/cncws/open-account-uploader/internal/ledger"
	"github.com/cncws/open-account-uploader/internal/watch"
)

const validPDF = "%PDF-1.7\n1 0 obj\n<<>>\nendobj\nxref\n0 2\n0000000000 65535 f \n0000000010 00000 n \ntrailer\n<<>>\nstartxref\n29\n%%EOF\n"

type fakeServer struct {
	mu         sync.Mutex
	status     int
	limits     int64
	uploads    int
	lastPath   string
	lastQuery  string
	dropUpload bool
}

func (f *fakeServer) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case "/fs/upload/limits":
		if f.status == http.StatusUnauthorized {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"max_bytes":` + itoa(f.limits) + `}`))
	case "/fs/upload":
		f.uploads++
		f.lastPath = r.URL.Path
		f.lastQuery = r.URL.RawQuery
		if f.dropUpload {
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, _ := hj.Hijack()
				_ = conn.Close()
				return
			}
		}
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(`{"ok":true}`))
	default:
		http.NotFound(w, r)
	}
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func setup(t *testing.T, f *fakeServer) (*Engine, config.Rule, string, *httptest.Server) {
	t.Helper()
	if f.limits == 0 {
		f.limits = 1 << 20
	}
	if f.status == 0 {
		f.status = http.StatusCreated
	}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	watchDir := filepath.Join(dir, "扫描件")
	if err := os.MkdirAll(watchDir, 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := ledger.Open(filepath.Join(dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	rule := config.Rule{
		ID: "r1", Enabled: true, WatchDir: watchDir,
		IncludeExt: []string{"pdf"}, Keywords: config.Keywords{Mode: "any", Terms: []string{}},
		TargetDir: "丙项目/材料收件箱",
	}
	cfg := config.Default()
	cfg.BaseURL = srv.URL + "/"
	cfg.Rules = []config.Rule{rule}
	e := New(Options{
		Config: cfg, Ledger: l, StagingDir: filepath.Join(dir, "staging"),
		Token:      func() (string, error) { return "sk_test", nil },
		HTTPClient: srv.Client(),
	})
	return e, rule, watchDir, srv
}

func writePDF(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProcessUploadSuccess(t *testing.T) {
	f := &fakeServer{}
	e, rule, watchDir, _ := setup(t, f)
	p := writePDF(t, watchDir, "开户证明.pdf", validPDF)
	rec, err := e.Process(context.Background(), watch.Candidate{RuleID: rule.ID, RuleName: "扫描件", SourcePath: p})
	if err != nil {
		t.Fatal(err)
	}
	if rec.State != ledger.Uploaded {
		t.Fatalf("state = %s err=%s", rec.State, rec.Error)
	}
	if rec.Workspace != "丙项目/材料收件箱" || !strings.HasPrefix(rec.TargetPath, "开户证明-") || !strings.HasSuffix(rec.TargetPath, ".pdf") || strings.Contains(rec.TargetPath, "/") {
		t.Fatalf("target = %q / %q", rec.Workspace, rec.TargetPath)
	}
	if f.uploads != 1 || !strings.Contains(f.lastQuery, "workspace=") || !strings.Contains(f.lastQuery, "path=") {
		t.Fatalf("uploads=%d query=%q", f.uploads, f.lastQuery)
	}
	if len(e.ledger.Active()) != 0 || len(e.ledger.History()) != 1 {
		t.Fatalf("active=%v history=%v", e.ledger.Active(), e.ledger.History())
	}
	if _, err := os.Stat(rec.StagedPath); err == nil && rec.StagedPath != "" {
		t.Fatal("staged file not cleaned")
	}
}

func TestProcessUploadsToHomeWhenTargetDirEmpty(t *testing.T) {
	f := &fakeServer{}
	e, rule, watchDir, _ := setup(t, f)
	cfg := e.config()
	cfg.Rules[0].TargetDir = ""
	e.SetConfig(cfg)
	p := writePDF(t, watchDir, "开户证明.pdf", validPDF)
	rec, err := e.Process(context.Background(), watch.Candidate{RuleID: rule.ID, SourcePath: p})
	if err != nil || rec.State != ledger.Uploaded {
		t.Fatalf("state=%s err=%v", rec.State, err)
	}
	if rec.Workspace != "" || strings.Contains(rec.TargetPath, "/") {
		t.Fatalf("home target = %q / %q", rec.Workspace, rec.TargetPath)
	}
	if f.uploads != 1 || strings.Contains(f.lastQuery, "workspace=") || !strings.Contains(f.lastQuery, "path=") {
		t.Fatalf("uploads=%d query=%q", f.uploads, f.lastQuery)
	}
}

func TestProcessExistsAndInvalidAndLimitAndAuth(t *testing.T) {
	t.Run("exists", func(t *testing.T) {
		f := &fakeServer{status: http.StatusConflict}
		e, rule, watchDir, _ := setup(t, f)
		p := writePDF(t, watchDir, "开户证明.pdf", validPDF)
		rec, err := e.Process(context.Background(), watch.Candidate{RuleID: rule.ID, SourcePath: p})
		if err != nil || rec.State != ledger.Exists {
			t.Fatalf("state=%s err=%v", rec.State, err)
		}
	})
	t.Run("invalid not uploaded", func(t *testing.T) {
		f := &fakeServer{}
		e, rule, watchDir, _ := setup(t, f)
		p := writePDF(t, watchDir, "坏文件.pdf", "%PDF-1.7\nbroken")
		rec, err := e.Process(context.Background(), watch.Candidate{RuleID: rule.ID, SourcePath: p})
		if err != nil || rec.State != ledger.Invalid {
			t.Fatalf("state=%s err=%v", rec.State, err)
		}
		if f.uploads != 0 {
			t.Fatalf("invalid file uploaded")
		}
		if !strings.Contains(rec.Error, "%%EOF") {
			t.Fatalf("error = %q", rec.Error)
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatal("source file was removed")
		}
	})
	t.Run("too large", func(t *testing.T) {
		f := &fakeServer{limits: 5}
		e, rule, watchDir, _ := setup(t, f)
		p := writePDF(t, watchDir, "开户证明.pdf", validPDF)
		rec, err := e.Process(context.Background(), watch.Candidate{RuleID: rule.ID, SourcePath: p})
		if err != nil || rec.State != ledger.FailedLimit {
			t.Fatalf("state=%s err=%v", rec.State, err)
		}
		if f.uploads != 0 {
			t.Fatal("oversized uploaded")
		}
	})
	t.Run("unauthorized", func(t *testing.T) {
		f := &fakeServer{status: http.StatusUnauthorized}
		e, rule, watchDir, _ := setup(t, f)
		p := writePDF(t, watchDir, "开户证明.pdf", validPDF)
		rec, err := e.Process(context.Background(), watch.Candidate{RuleID: rule.ID, SourcePath: p})
		if err != nil || rec.State != ledger.FailedAuth {
			t.Fatalf("state=%s err=%v", rec.State, err)
		}
	})
}

func TestUnknownThenRetrySameContent(t *testing.T) {
	f := &fakeServer{dropUpload: true}
	e, rule, watchDir, _ := setup(t, f)
	p := writePDF(t, watchDir, "开户证明.pdf", validPDF)
	rec, err := e.Process(context.Background(), watch.Candidate{RuleID: rule.ID, SourcePath: p})
	if err != nil || rec.State != ledger.Unknown {
		t.Fatalf("state=%s err=%v", rec.State, err)
	}
	if rec.StagedPath == "" {
		t.Fatal("unknown result dropped staged file")
	}
	if _, err := os.Stat(rec.StagedPath); err != nil {
		t.Fatal("staged file missing")
	}
	if len(e.ledger.Active()) != 1 {
		t.Fatalf("active = %v", e.ledger.Active())
	}
	// 服务器恢复后重试：同一目标路径，成功并清理暂存。
	f.mu.Lock()
	f.dropUpload = false
	f.status = http.StatusCreated
	f.mu.Unlock()
	out, err := e.Retry(context.Background(), rec.ID)
	if err != nil || out.State != ledger.Uploaded {
		t.Fatalf("retry state=%s err=%v", out.State, err)
	}
	if out.TargetPath != rec.TargetPath {
		t.Fatalf("target changed on retry: %q -> %q", rec.TargetPath, out.TargetPath)
	}
	if len(e.ledger.Active()) != 0 || len(e.ledger.History()) != 1 {
		t.Fatalf("active=%v history=%v", e.ledger.Active(), e.ledger.History())
	}
	if _, err := os.Stat(rec.StagedPath); !os.IsNotExist(err) {
		t.Fatal("staged file kept after success")
	}
}

func TestRetryInvalidAfterFix(t *testing.T) {
	f := &fakeServer{}
	e, rule, watchDir, _ := setup(t, f)
	p := writePDF(t, watchDir, "开户证明.pdf", "%PDF-1.7\nbroken")
	rec, err := e.Process(context.Background(), watch.Candidate{RuleID: rule.ID, SourcePath: p})
	if err != nil || rec.State != ledger.Invalid {
		t.Fatalf("first = %s %v", rec.State, err)
	}
	writePDF(t, watchDir, "开户证明.pdf", validPDF)
	out, err := e.Retry(context.Background(), rec.ID)
	if err != nil || out.State != ledger.Uploaded {
		t.Fatalf("retry = %s %v", out.State, err)
	}
	if len(e.ledger.History()) != 2 {
		t.Fatalf("history = %+v", e.ledger.History())
	}
}

func TestRuleDisabledSkipped(t *testing.T) {
	f := &fakeServer{}
	e, rule, watchDir, _ := setup(t, f)
	p := writePDF(t, watchDir, "开户证明.pdf", validPDF)
	cfg := e.config()
	cfg.Rules[0].Enabled = false
	e.SetConfig(cfg)
	if _, err := e.Process(context.Background(), watch.Candidate{RuleID: rule.ID, SourcePath: p}); err == nil {
		t.Fatal("disabled rule processed")
	}
}
