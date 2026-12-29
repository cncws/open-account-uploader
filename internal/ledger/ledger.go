// Package ledger 持久化上传状态与永久上传历史。
package ledger

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// State 是候选文件的生命周期状态。
type State string

const (
	Discovered   State = "discovered"
	Stabilizing  State = "stabilizing"
	Staged       State = "staged"
	Validated    State = "validated"
	Queued       State = "queued"
	Uploading    State = "uploading"
	Uploaded     State = "uploaded"
	Exists       State = "exists"
	Invalid      State = "invalid"
	Unsupported  State = "unsupported"
	FailedLimit  State = "failed_limit"
	FailedAuth   State = "failed_auth"
	FailedUpload State = "failed_upload"
	Unknown      State = "unknown"
)

// Terminal 判断状态是否已终结：终结记录进入永久历史，不再占用活跃队列。
func Terminal(s State) bool {
	switch s {
	case Uploaded, Exists, Invalid, Unsupported, FailedLimit, FailedAuth, FailedUpload:
		return true
	}
	return false
}

// Record 是一条候选文件记录；每次状态转换追加一行到事件日志。
type Record struct {
	ID          string    `json:"id"`
	Time        time.Time `json:"time"`
	RuleID      string    `json:"rule_id,omitempty"`
	RuleName    string    `json:"rule_name,omitempty"`
	SourcePath  string    `json:"source_path,omitempty"`
	Size        int64     `json:"size,omitempty"`
	SHA256      string    `json:"sha256,omitempty"`
	Workspace   string    `json:"workspace,omitempty"`   // 目标目录（home 相对路径）
	TargetPath  string    `json:"target_path,omitempty"` // 目标文件名（内容寻址）
	State       State     `json:"state"`
	Attempts    int       `json:"attempts,omitempty"`
	Error       string    `json:"error,omitempty"`
	Note        string    `json:"note,omitempty"`
	DurationMS  int64     `json:"duration_ms,omitempty"`
	StagedPath  string    `json:"staged_path,omitempty"`
	RuleEnabled bool      `json:"-"`
}

// Ledger 是事件日志的读写封装。事件只追加、永不清理，因此历史永久保留。
type Ledger struct {
	mu      sync.Mutex
	dir     string
	path    string
	active  map[string]Record
	history map[string]Record
	now     func() time.Time
}

// Open 打开或创建账本，重放事件日志重建状态。
func Open(dir string) (*Ledger, error) {
	if dir == "" {
		return nil, errors.New("账本目录不能为空")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建账本目录失败: %w", err)
	}
	l := &Ledger{
		dir:     dir,
		path:    filepath.Join(dir, "events.jsonl"),
		active:  map[string]Record{},
		history: map[string]Record{},
		now:     time.Now,
	}
	if err := l.load(); err != nil {
		return nil, err
	}
	return l, nil
}

func (l *Ledger) load() error {
	f, err := os.Open(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("打开账本失败: %w", err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" {
			continue
		}
		var rec Record
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return fmt.Errorf("账本第 %d 行损坏: %w", line, err)
		}
		l.apply(rec)
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("读取账本失败: %w", err)
	}
	return nil
}

func (l *Ledger) apply(rec Record) {
	if rec.ID == "" {
		return
	}
	if Terminal(rec.State) {
		delete(l.active, rec.ID)
		l.history[rec.ID] = rec
		return
	}
	delete(l.history, rec.ID)
	l.active[rec.ID] = rec
}

// Path 返回事件日志路径。
func (l *Ledger) Path() string { return l.path }

// NewID 生成一条记录 ID。
func NewID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "h_" + hex.EncodeToString(b[:])
}

// Record 追加一条记录并更新内存状态。ID 为空时自动生成。
func (l *Ledger) Record(rec Record) (Record, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if rec.ID == "" {
		rec.ID = NewID()
	}
	if rec.State == "" {
		rec.State = Discovered
	}
	if rec.Time.IsZero() {
		rec.Time = l.now().UTC()
	}
	if prev, ok := l.active[rec.ID]; ok {
		rec = mergeIdentity(rec, prev)
	} else if prev, ok := l.history[rec.ID]; ok {
		rec = mergeIdentity(rec, prev)
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return Record{}, fmt.Errorf("编码账本记录失败: %w", err)
	}
	raw = append(raw, '\n')
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return Record{}, fmt.Errorf("打开账本写入失败: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return Record{}, fmt.Errorf("写账本失败: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return Record{}, fmt.Errorf("同步账本失败: %w", err)
	}
	if err := f.Close(); err != nil {
		return Record{}, fmt.Errorf("关闭账本失败: %w", err)
	}
	l.apply(rec)
	return rec, nil
}

func mergeIdentity(rec, prev Record) Record {
	if rec.RuleID == "" {
		rec.RuleID = prev.RuleID
	}
	if rec.RuleName == "" {
		rec.RuleName = prev.RuleName
	}
	if rec.SourcePath == "" {
		rec.SourcePath = prev.SourcePath
	}
	if rec.Size == 0 {
		rec.Size = prev.Size
	}
	if rec.SHA256 == "" {
		rec.SHA256 = prev.SHA256
	}
	if rec.Workspace == "" {
		rec.Workspace = prev.Workspace
	}
	if rec.TargetPath == "" {
		rec.TargetPath = prev.TargetPath
	}
	if rec.StagedPath == "" {
		rec.StagedPath = prev.StagedPath
	}
	return rec
}

// Active 返回未终结的记录，按时间倒序。
func (l *Ledger) Active() []Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Record, 0, len(l.active))
	for _, r := range l.active {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out
}

// History 返回永久历史（已终结记录），按时间倒序。
func (l *Ledger) History() []Record {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Record, 0, len(l.history))
	for _, r := range l.history {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.After(out[j].Time) })
	return out
}

// ByID 返回一条最新记录。
func (l *Ledger) ByID(id string) (Record, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r, ok := l.active[id]; ok {
		return r, true
	}
	r, ok := l.history[id]
	return r, ok
}

// QueryHistory 按状态组与文本筛选历史。group 取 all/ok/fail/pending；query 匹配文件名或目标路径。
func (l *Ledger) QueryHistory(group, query string) []Record {
	rows := l.History()
	q := strings.ToLower(strings.TrimSpace(query))
	out := make([]Record, 0, len(rows))
	for _, r := range rows {
		switch group {
		case "ok":
			if r.State != Uploaded && r.State != Exists {
				continue
			}
		case "fail":
			if r.State == Uploaded || r.State == Exists {
				continue
			}
		case "pending":
			// 历史只含终结记录；保留分组以便将来筛选。
			continue
		}
		if q != "" {
			hay := strings.ToLower(r.SourcePath + " " + r.TargetPath + " " + r.RuleName + " " + r.Error)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, r)
	}
	return out
}

// Summary 统计历史数量。
type Summary struct {
	Total  int
	OK     int
	Exists int
	Failed int
}

// Summary 返回历史统计。
func (l *Ledger) Summary() Summary {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := Summary{Total: len(l.history)}
	for _, r := range l.history {
		switch r.State {
		case Uploaded:
			s.OK++
		case Exists:
			s.Exists++
		default:
			s.Failed++
		}
	}
	return s
}
