package watch

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cncws/open-account-uploader/internal/config"
)

func testRule(dir string) config.Rule {
	return config.Rule{
		ID:           "r1",
		Enabled:      true,
		WatchDir:     dir,
		IncludeExt:   []string{"pdf", "zip"},
		Keywords:     config.Keywords{Mode: "any", Terms: []string{"开户", "合同"}},
		ExcludeGlobs: []string{"*.tmp"},
		Workspace:    "丙项目",
		TargetPrefix: "材料收件箱",
	}
}

func writeFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMatch(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "scan")
	r := testRule(dir)
	cases := []struct {
		name string
		want bool
	}{
		{"开户证明.pdf", true},
		{"合同扫描件.PDF", true},
		{"合同扫描件.xlsx", false},     // 扩展名不符
		{"其他.pdf", false},         // 无关键字
		{".hidden-开户.pdf", false}, // 隐藏文件
		{"~$开户.docx", false},      // 临时文件
		{"开户.zip", true},
		{"开户.pdf.tmp", false}, // 临时后缀
	}
	for _, tc := range cases {
		if got := Match(r, filepath.Join(dir, tc.name)); got != tc.want {
			t.Errorf("Match(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
	all := r
	all.Keywords.Mode = "all"
	all.Keywords.Terms = []string{"开户", "合同"}
	if Match(all, filepath.Join(dir, "开户材料.pdf")) {
		t.Errorf("all mode matched when missing 合同")
	}
	if !Match(all, filepath.Join(dir, "开户合同材料.pdf")) {
		t.Errorf("all mode missed both terms")
	}
	disabled := r
	disabled.Enabled = false
	if Match(disabled, filepath.Join(dir, "开户证明.pdf")) {
		t.Errorf("disabled rule matched")
	}
}

func TestBaselineAndStabilize(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "old-开户.pdf"), "old")
	r := testRule(dir)
	s := New([]config.Rule{r})
	if errs := s.Baseline(); len(errs) != 0 {
		t.Fatalf("baseline errs = %v", errs)
	}
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	if got, _ := s.Scan(now); len(got) != 0 {
		t.Fatalf("baseline file emitted: %+v", got)
	}
	newFile := filepath.Join(dir, "新开户.pdf")
	writeFile(t, newFile, "new")
	if got, _ := s.Scan(now); len(got) != 0 {
		t.Fatalf("emitted before stabilize: %+v", got)
	}
	if got, _ := s.Scan(now.Add(1 * time.Second)); len(got) != 0 {
		t.Fatalf("emitted too early: %+v", got)
	}
	if got, _ := s.Scan(now.Add(3 * time.Second)); len(got) != 1 || filepath.Base(got[0].SourcePath) != "新开户.pdf" {
		t.Fatalf("stable candidate = %+v", got)
	}
	if got, _ := s.Scan(now.Add(4 * time.Second)); len(got) != 0 {
		t.Fatalf("candidate emitted twice: %+v", got)
	}
	// 修改内容后重新稳定并触发。
	writeFile(t, newFile, "new-content")
	now2 := now.Add(10 * time.Second)
	if got, _ := s.Scan(now2); len(got) != 0 {
		t.Fatalf("emitted modified before stabilize: %+v", got)
	}
	if got, _ := s.Scan(now2.Add(3 * time.Second)); len(got) != 1 {
		t.Fatalf("modified candidate = %+v", got)
	}
}

func TestBaselineSkipsIgnoredDirs(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".git", "开户.pdf"), "x")
	writeFile(t, filepath.Join(dir, "已上传", "开户.pdf"), "x")
	r := testRule(dir)
	s := New([]config.Rule{r})
	_ = s.Baseline()
	newFile := filepath.Join(dir, ".git", "新开户.pdf")
	writeFile(t, newFile, "x")
	now := time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)
	_, _ = s.Scan(now)
	if got, _ := s.Scan(now.Add(3 * time.Second)); len(got) != 0 {
		t.Fatalf("ignored dir emitted: %+v", got)
	}
}
