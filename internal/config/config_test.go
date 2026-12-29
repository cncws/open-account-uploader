package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDefaultAndSaveRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Version != CurrentVersion || cfg.UpdateSource != UpdateSourceMirror || !cfg.Notify.Failure || cfg.BaseURL != DefaultBaseURL {
		t.Fatalf("defaults = %+v", cfg)
	}
	cfg.Rules = []Rule{{
		ID:           NewRuleID(),
		Enabled:      true,
		WatchDir:     `D:\扫描件`,
		IncludeExt:   []string{".PDF", "zip", "pdf"},
		Keywords:     Keywords{Mode: "ALL", Terms: []string{"开户", " ", "合同", "开户"}},
		ExcludeGlobs: []string{"*.tmp"},
		Workspace:    "丙项目",
		TargetPrefix: `材料收件箱\`,
	}}
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	r := got.Rules[0]
	if r.Keywords.Mode != "all" || len(r.Keywords.Terms) != 2 {
		t.Fatalf("keywords = %+v", r.Keywords)
	}
	if strings.Join(r.IncludeExt, ",") != "pdf,zip" {
		t.Fatalf("exts = %v", r.IncludeExt)
	}
	if r.TargetPrefix != "材料收件箱" {
		t.Fatalf("prefix = %q", r.TargetPrefix)
	}
	raw, _ := os.ReadFile(path)
	if !strings.HasSuffix(string(raw), "\n") || !strings.Contains(string(raw), "  \"") {
		t.Fatalf("config formatting:\n%s", raw)
	}
}

func TestValidateRejectsBadRules(t *testing.T) {
	cfg := Default()
	cfg.Rules = []Rule{{ID: "a", Enabled: true, WatchDir: `D:\a`, Workspace: "p", TargetPrefix: "a/../b", Keywords: Keywords{Mode: "any"}}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "..") {
		t.Fatalf("err = %v", err)
	}
	cfg.Rules[0].TargetPrefix = "a\\b"
	if err := cfg.Validate(); err == nil {
		t.Fatal("backslash prefix accepted")
	}
	cfg.Rules[0].TargetPrefix = ""
	cfg.Rules[0].Workspace = ""
	if err := cfg.Validate(); err == nil {
		t.Fatal("empty workspace accepted")
	}
	cfg = Default()
	cfg.UpdateSource = "other"
	if err := cfg.Validate(); err == nil {
		t.Fatal("bad update source accepted")
	}
	cfg = Default()
	cfg.BaseURL = "https://host/path?x=1"
	if err := cfg.Validate(); err == nil {
		t.Fatal("query base url accepted")
	}
}

func TestBaseURLNormalizesAndDefaults(t *testing.T) {
	cfg := Default()
	cfg.BaseURL = "http://pycordis.localserver.test/open-account/"
	cfg.Normalize()
	if cfg.BaseURL != DefaultBaseURL {
		t.Fatalf("base = %q", cfg.BaseURL)
	}
	cfg.BaseURL = " "
	cfg.Normalize()
	if cfg.BaseURL != DefaultBaseURL {
		t.Fatalf("empty base = %q", cfg.BaseURL)
	}
}

func TestTargetPathContentAddressed(t *testing.T) {
	got := TargetPath("/材料收件箱/", "开户证明.PDF", "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08")
	if got != "材料收件箱/开户证明-9f86d081884c.PDF" {
		t.Fatalf("got %q", got)
	}
	got = TargetPath("", "archive.tar.gz", "abcdef0123456789")
	if got != "archive.tar-abcdef012345.gz" {
		t.Fatalf("got %q", got)
	}
	got = TargetPath("a", "noext", "1234567890ab")
	if got != "a/noext-1234567890ab" {
		t.Fatalf("got %q", got)
	}
}
