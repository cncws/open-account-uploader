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
		Workspace:    `丙项目\子目录\`,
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
	if r.Workspace != "丙项目/子目录" {
		t.Fatalf("workspace = %q", r.Workspace)
	}
	raw, _ := os.ReadFile(path)
	if !strings.HasSuffix(string(raw), "\n") || !strings.Contains(string(raw), "  \"") {
		t.Fatalf("config formatting:\n%s", raw)
	}
}

func TestValidateRejectsBadRules(t *testing.T) {
	cfg := Default()
	cfg.Rules = []Rule{{ID: "a", Enabled: true, WatchDir: `D:\a`, Workspace: "a/../b", Keywords: Keywords{Mode: "any"}}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "..") {
		t.Fatalf("err = %v", err)
	}
	cfg.Rules[0].Workspace = "a\\b"
	if err := cfg.Validate(); err == nil {
		t.Fatal("backslash workspace accepted")
	}
	cfg.Rules[0].Workspace = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("empty workspace rejected for legacy config: %v", err)
	}
	cfg.Rules[0].Workspace = "a//b"
	if err := cfg.Validate(); err == nil {
		t.Fatal("empty segment accepted")
	}
	cfg = Default()
	cfg.DongdongUserID = "12345"
	if err := cfg.Validate(); err == nil {
		t.Fatal("bad dongdong id accepted")
	}
	cfg.DongdongUserID = "012345a"
	if err := cfg.Validate(); err == nil {
		t.Fatal("non-digit dongdong id accepted")
	}
	cfg.DongdongUserID = "012345"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid dongdong id rejected: %v", err)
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

func TestTargetNameContentAddressed(t *testing.T) {
	got := TargetName("开户证明.PDF", "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08")
	if got != "开户证明-9f86d081884c.PDF" {
		t.Fatalf("got %q", got)
	}
	got = TargetName("archive.tar.gz", "abcdef0123456789")
	if got != "archive.tar-abcdef012345.gz" {
		t.Fatalf("got %q", got)
	}
	got = TargetName("noext", "1234567890ab")
	if got != "noext-1234567890ab" {
		t.Fatalf("got %q", got)
	}
}

func TestLegacyRuleMigratesToWorkspace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	legacy := `{"version":1,"base_url":"http://example.test","rules":[{"id":"r1","enabled":true,"watch_dir":"/tmp/in","include_ext":["pdf"],"keywords":{"mode":"any","terms":[]},"workspace":"丙项目","target_prefix":"材料收件箱/"}],"notify":{"success":"summary","failure":true},"start_at_login":false,"update_source":"mirror"}`
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Rules) != 1 || cfg.Rules[0].Workspace != "丙项目" {
		t.Fatalf("migrated rule = %+v", cfg.Rules)
	}

	legacyDir := `{"version":1,"base_url":"http://example.test","rules":[{"id":"r2","enabled":true,"watch_dir":"/tmp/in","include_ext":["pdf"],"keywords":{"mode":"any","terms":[]},"target_dir":"1844/test"}],"notify":{"success":"summary","failure":true},"start_at_login":false,"update_source":"mirror"}`
	path2 := filepath.Join(dir, "config2.json")
	if err := os.WriteFile(path2, []byte(legacyDir), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg2, err := Load(path2)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg2.Rules) != 1 || cfg2.Rules[0].Workspace != "1844/test" {
		t.Fatalf("migrated target_dir rule = %+v", cfg2.Rules)
	}
}
