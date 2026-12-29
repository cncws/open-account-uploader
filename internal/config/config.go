// Package config 读写本机规则配置。
package config

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// CurrentVersion 是当前配置结构版本。
	CurrentVersion = 1

	// UpdateSourceMirror 默认使用 gh-proxy.org 镜像并回退 GitHub 直链。
	UpdateSourceMirror = "mirror"
	// UpdateSourceGitHub 只使用 GitHub 官方源。
	UpdateSourceGitHub = "github"

	// DefaultBaseURL 是内置的默认服务地址。
	DefaultBaseURL = "http://pycordis.localserver.test/open-account"
)

// Keywords 是文件名关键字规则。
type Keywords struct {
	Mode  string   `json:"mode"`
	Terms []string `json:"terms"`
}

// Rule 是一条监听规则：监听目录到已登记项目根目录的映射。
type Rule struct {
	ID           string   `json:"id"`
	Enabled      bool     `json:"enabled"`
	WatchDir     string   `json:"watch_dir"`
	IncludeExt   []string `json:"include_ext"`
	Keywords     Keywords `json:"keywords"`
	ExcludeGlobs []string `json:"exclude_globs"`
	Workspace    string   `json:"workspace,omitempty"`
}

// UnmarshalJSON 兼容旧配置中的 target_prefix 与 target_dir；目标位置统一为项目路径。
func (r *Rule) UnmarshalJSON(data []byte) error {
	type ruleAlias Rule
	aux := struct {
		*ruleAlias
		TargetDir    string `json:"target_dir"`
		TargetPrefix string `json:"target_prefix"`
	}{ruleAlias: (*ruleAlias)(r)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	_ = aux.TargetPrefix
	if strings.TrimSpace(r.Workspace) == "" && strings.TrimSpace(aux.TargetDir) != "" {
		r.Workspace = strings.TrimSpace(aux.TargetDir)
	}
	return nil
}

// Notify 是本机通知偏好。
type Notify struct {
	Success string `json:"success"`
	Failure bool   `json:"failure"`
}

// Config 是本机配置文件内容。
type Config struct {
	Version        int    `json:"version"`
	BaseURL        string `json:"base_url"`
	Rules          []Rule `json:"rules"`
	Notify         Notify `json:"notify"`
	DongdongUserID string `json:"dongdong_user_id,omitempty"`
	StartAtLogin   bool   `json:"start_at_login"`
	UpdateSource   string `json:"update_source"`
}

// Default 返回带安全默认值的新配置。
func Default() Config {
	return Config{
		Version:      CurrentVersion,
		BaseURL:      DefaultBaseURL,
		Notify:       Notify{Success: "summary", Failure: true},
		UpdateSource: UpdateSourceMirror,
	}
}

// Load 读取配置；文件不存在时返回默认配置。
func Load(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("读取配置失败: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("配置不是合法 JSON: %w", err)
	}
	if cfg.Version == 0 {
		cfg.Version = CurrentVersion
	}
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Save 原子写入配置：临时文件写完后改名，权限仅当前用户可读写。
func Save(path string, cfg Config) error {
	cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("编码配置失败: %w", err)
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("创建配置目录失败: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时配置失败: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("写配置失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("同步配置失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("关闭配置失败: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("替换配置失败: %w", err)
	}
	return nil
}

// Normalize 归一化规则字段，便于匹配和界面展示。
func (c *Config) Normalize() {
	if c.Version == 0 {
		c.Version = CurrentVersion
	}
	c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if c.BaseURL == "" {
		c.BaseURL = DefaultBaseURL
	}
	if c.UpdateSource == "" {
		c.UpdateSource = UpdateSourceMirror
	}
	if c.Notify.Success == "" {
		c.Notify.Success = "summary"
	}
	c.DongdongUserID = strings.TrimSpace(c.DongdongUserID)
	if c.Rules == nil {
		c.Rules = []Rule{}
	}
	for i := range c.Rules {
		r := &c.Rules[i]
		r.WatchDir = strings.TrimSpace(r.WatchDir)
		r.Workspace = normalizeDir(r.Workspace)
		r.IncludeExt = normalizeExts(r.IncludeExt)
		r.ExcludeGlobs = normalizeStrings(r.ExcludeGlobs)
		r.Keywords.Mode = strings.ToLower(strings.TrimSpace(r.Keywords.Mode))
		if r.Keywords.Mode != "all" {
			r.Keywords.Mode = "any"
		}
		r.Keywords.Terms = normalizeStrings(r.Keywords.Terms)
		if r.Keywords.Terms == nil {
			r.Keywords.Terms = []string{}
		}
		if r.ExcludeGlobs == nil {
			r.ExcludeGlobs = []string{}
		}
		if r.IncludeExt == nil {
			r.IncludeExt = []string{}
		}
	}
}

func normalizeDir(v string) string {
	v = strings.TrimSpace(strings.ReplaceAll(v, "\\", "/"))
	v = strings.Trim(v, "/")
	if v == "" {
		return ""
	}
	parts := strings.Split(v, "/")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return strings.Join(parts, "/")
}

func normalizeExts(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(v), ".")))
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

func normalizeStrings(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]bool{}
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// Validate 校验配置；错误信息面向界面可直接展示。
func (c Config) Validate() error {
	if c.Version != CurrentVersion {
		return fmt.Errorf("不支持的配置版本: %d", c.Version)
	}
	if c.BaseURL != "" {
		if err := validateBaseURL(c.BaseURL); err != nil {
			return err
		}
	}
	switch c.UpdateSource {
	case UpdateSourceMirror, UpdateSourceGitHub:
	default:
		return fmt.Errorf("更新的来源选项非法: %q", c.UpdateSource)
	}
	switch c.Notify.Success {
	case "summary", "each", "off":
	default:
		return fmt.Errorf("成功通知方式非法: %q", c.Notify.Success)
	}
	if c.DongdongUserID != "" && !ValidDongdongUserID(c.DongdongUserID) {
		return errors.New("咚咚工号须为 6 位数字")
	}
	seen := map[string]bool{}
	for i, r := range c.Rules {
		if err := r.Validate(); err != nil {
			return fmt.Errorf("规则 %d: %w", i+1, err)
		}
		if seen[r.ID] {
			return fmt.Errorf("规则 ID 重复: %s", r.ID)
		}
		seen[r.ID] = true
	}
	return nil
}

func validateBaseURL(raw string) error {
	u := strings.TrimSpace(raw)
	if u == "" {
		return errors.New("服务器地址不能为空")
	}
	if !strings.HasPrefix(u, "https://") && !strings.HasPrefix(u, "http://") {
		return errors.New("服务器地址须为 http(s) 地址")
	}
	rest := strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	if rest == "" || strings.ContainsAny(rest, "?#") {
		return errors.New("服务器地址不能包含查询串或片段")
	}
	return nil
}

// Validate 校验单条规则。
func (r Rule) Validate() error {
	if strings.TrimSpace(r.ID) == "" {
		return errors.New("规则 ID 不能为空")
	}
	if strings.TrimSpace(r.WatchDir) == "" {
		return errors.New("监听文件夹不能为空")
	}
	if r.Workspace != "" {
		if err := validateDirPath(r.Workspace); err != nil {
			return err
		}
	}
	if r.Keywords.Mode != "any" && r.Keywords.Mode != "all" {
		return fmt.Errorf("关键字匹配模式非法: %q", r.Keywords.Mode)
	}
	return nil
}

func validateDirPath(dir string) error {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil
	}
	if strings.Contains(dir, "\\") {
		return errors.New("目标目录须使用 / 分隔")
	}
	if strings.HasPrefix(dir, "/") {
		return errors.New("目标目录不能以 / 开头")
	}
	for _, part := range strings.Split(dir, "/") {
		if part == "" || part == "." || part == ".." {
			return errors.New("目标目录不能包含空段、. 或 ..")
		}
	}
	return nil
}

// NewRuleID 生成一个稳定的短随机规则 ID。
func NewRuleID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "r_" + hex.EncodeToString(b[:])
}

// FindRule 返回指定 ID 的规则，找不到时返回 -1。
func (c Config) FindRule(id string) int {
	for i := range c.Rules {
		if c.Rules[i].ID == id {
			return i
		}
	}
	return -1
}

// ValidDongdongUserID 判断是否为 6 位数字咚咚员工工号。
func ValidDongdongUserID(id string) bool {
	if len(id) != 6 {
		return false
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// TargetName 按内容寻址生成上传文件名。
func TargetName(baseName, sha256Hex string) string {
	stem := baseName
	ext := ""
	if i := strings.LastIndex(baseName, "."); i > 0 {
		stem, ext = baseName[:i], baseName[i:]
	}
	short := sha256Hex
	if len(short) > 12 {
		short = short[:12]
	}
	if short == "" {
		return baseName
	}
	return stem + "-" + short + ext
}

// Now 供测试替换时钟。
var Now = time.Now
