// Package watch 负责目录扫描、规则过滤与稳定判定。
package watch

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/cncws/open-account-uploader/internal/config"
)

// DefaultStabilize 是文件大小与修改时间保持不变的最短时间。
const DefaultStabilize = 2 * time.Second

// Candidate 是稳定后等待上传的文件。
type Candidate struct {
	RuleID     string
	RuleName   string
	SourcePath string
	Size       int64
	ModTime    time.Time
}

type fileSig struct {
	size int64
	mod  time.Time
}

type pending struct {
	sig   fileSig
	first time.Time
}

// Scanner 周期扫描监听目录；启动时先建立基线，不把已有历史文件当新文件。
type Scanner struct {
	rules     []config.Rule
	stabilize time.Duration
	seen      map[string]fileSig
	pending   map[string]pending
}

// New 创建扫描器。
func New(rules []config.Rule) *Scanner {
	return &Scanner{
		rules:     cloneRules(rules),
		stabilize: DefaultStabilize,
		seen:      map[string]fileSig{},
		pending:   map[string]pending{},
	}
}

// SetStabilize 调整稳定判定时间（测试使用）。
func (s *Scanner) SetStabilize(d time.Duration) { s.stabilize = d }

// SetRules 替换规则集，保留已有 seen 记录。
func (s *Scanner) SetRules(rules []config.Rule) {
	s.rules = cloneRules(rules)
	active := map[string]bool{}
	for _, r := range s.rules {
		active[r.ID] = true
	}
	for k := range s.pending {
		id, _, _ := strings.Cut(k, "\x00")
		if !active[id] {
			delete(s.pending, k)
		}
	}
}

func cloneRules(in []config.Rule) []config.Rule {
	out := make([]config.Rule, len(in))
	copy(out, in)
	return out
}

func key(ruleID, p string) string { return ruleID + "\x00" + p }

// Baseline 记录当前目录已有文件，不产生候选。
func (s *Scanner) Baseline() []error {
	var errs []error
	for _, r := range s.rules {
		if !r.Enabled || strings.TrimSpace(r.WatchDir) == "" {
			continue
		}
		_ = filepath.WalkDir(r.WatchDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if d == nil || p == r.WatchDir {
					errs = append(errs, err)
				}
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if p != r.WatchDir && ignoreDir(r, p) {
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || !Match(r, p) {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			s.seen[key(r.ID, p)] = fileSig{size: info.Size(), mod: info.ModTime()}
			return nil
		})
	}
	return errs
}

// Scan 扫描一次：新出现或变化的文件连续稳定 stabilize 后作为候选返回。
func (s *Scanner) Scan(now time.Time) ([]Candidate, []error) {
	var out []Candidate
	var errs []error
	present := map[string]bool{}
	for _, r := range s.rules {
		if !r.Enabled || strings.TrimSpace(r.WatchDir) == "" {
			continue
		}
		_ = filepath.WalkDir(r.WatchDir, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if d == nil || p == r.WatchDir {
					errs = append(errs, err)
				}
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if p != r.WatchDir && ignoreDir(r, p) {
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || !Match(r, p) {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			k := key(r.ID, p)
			present[k] = true
			sig := fileSig{size: info.Size(), mod: info.ModTime()}
			if prev, ok := s.seen[k]; ok && prev.size == sig.size && prev.mod.Equal(sig.mod) {
				delete(s.pending, k)
				return nil
			}
			cur, ok := s.pending[k]
			if !ok || cur.sig.size != sig.size || !cur.sig.mod.Equal(sig.mod) {
				s.pending[k] = pending{sig: sig, first: now}
				return nil
			}
			if now.Sub(cur.first) < s.stabilize {
				return nil
			}
			delete(s.pending, k)
			s.seen[k] = sig
			out = append(out, Candidate{RuleID: r.ID, RuleName: ruleName(r), SourcePath: p, Size: sig.size, ModTime: sig.mod})
			return nil
		})
	}
	// 删除已不存在文件的记录，文件重新出现时可再次触发。
	for k := range s.seen {
		if !present[k] {
			delete(s.seen, k)
		}
	}
	return out, errs
}

func ruleName(r config.Rule) string {
	if strings.TrimSpace(r.WatchDir) == "" {
		return r.ID
	}
	return filepath.Base(r.WatchDir)
}

func ignoreDir(r config.Rule, dir string) bool {
	base := filepath.Base(dir)
	if strings.HasPrefix(base, ".") || base == "已上传" {
		return true
	}
	rel, err := filepath.Rel(r.WatchDir, dir)
	if err != nil {
		return false
	}
	return excluded(r, rel, true)
}

// Match 判断文件是否满足一条规则。
func Match(r config.Rule, filePath string) bool {
	if !r.Enabled {
		return false
	}
	base := filepath.Base(filePath)
	if strings.HasPrefix(base, ".") || strings.HasPrefix(base, "~$") {
		return false
	}
	lowerBase := strings.ToLower(base)
	for _, suffix := range []string{".tmp", ".part", ".crdownload"} {
		if strings.HasSuffix(lowerBase, suffix) {
			return false
		}
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(base), "."))
	if len(r.IncludeExt) > 0 {
		ok := false
		for _, want := range r.IncludeExt {
			if strings.EqualFold(strings.TrimPrefix(want, "."), ext) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	terms := r.Keywords.Terms
	if len(terms) > 0 {
		matched := 0
		for _, term := range terms {
			if strings.Contains(lowerBase, strings.ToLower(strings.TrimSpace(term))) {
				matched++
			}
		}
		if r.Keywords.Mode == "all" {
			if matched != len(terms) {
				return false
			}
		} else if matched == 0 {
			return false
		}
	}
	rel, err := filepath.Rel(r.WatchDir, filePath)
	if err != nil {
		rel = base
	}
	if excluded(r, rel, false) {
		return false
	}
	return true
}

func excluded(r config.Rule, rel string, isDir bool) bool {
	rel = filepath.ToSlash(rel)
	base := path.Base(rel)
	for _, pat := range r.ExcludeGlobs {
		pat = filepath.ToSlash(strings.TrimSpace(pat))
		if pat == "" {
			continue
		}
		if ok, _ := path.Match(pat, base); ok {
			return true
		}
		if ok, _ := path.Match(pat, rel); ok {
			return true
		}
	}
	_ = isDir
	return false
}

// WalkError 包装扫描错误。
var WalkError = errors.New("扫描监听目录失败")

// _ 确保 os 包在 Windows 构建时保留。
var _ = os.PathSeparator
