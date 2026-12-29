// Package pipeline 串联暂存、校验、上传与账本记录。
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/cncws/open-account-uploader/internal/auth"
	"github.com/cncws/open-account-uploader/internal/config"
	"github.com/cncws/open-account-uploader/internal/ledger"
	"github.com/cncws/open-account-uploader/internal/upload"
	"github.com/cncws/open-account-uploader/internal/validate"
	"github.com/cncws/open-account-uploader/internal/watch"
)

// Options 配置处理引擎。
type Options struct {
	Config     config.Config
	Ledger     *ledger.Ledger
	StagingDir string
	Token      func() (string, error)
	HTTPClient *http.Client
	Notify     func(kind string, rec ledger.Record)
	OnChange   func()
}

// Engine 串行处理候选文件。
type Engine struct {
	mu         sync.Mutex
	cfg        config.Config
	ledger     *ledger.Ledger
	stagingDir string
	token      func() (string, error)
	httpClient *http.Client
	notify     func(kind string, rec ledger.Record)
	onChange   func()
}

// New 创建处理引擎。
func New(opts Options) *Engine {
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	if opts.Token == nil {
		opts.Token = func() (string, error) { return "", auth.ErrNotFound }
	}
	return &Engine{
		cfg:        opts.Config,
		ledger:     opts.Ledger,
		stagingDir: opts.StagingDir,
		token:      opts.Token,
		httpClient: client,
		notify:     opts.Notify,
		onChange:   opts.OnChange,
	}
}

// SetConfig 更新运行配置。
func (e *Engine) SetConfig(cfg config.Config) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cfg = cfg
}

func (e *Engine) config() config.Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg
}

func (e *Engine) changed() {
	if e.onChange != nil {
		e.onChange()
	}
}

func (e *Engine) record(rec ledger.Record) (ledger.Record, error) {
	out, err := e.ledger.Record(rec)
	if err == nil {
		e.changed()
	}
	return out, err
}

func (e *Engine) emit(kind string, rec ledger.Record) {
	if e.notify != nil {
		e.notify(kind, rec)
	}
}

// Process 处理一个稳定候选：暂存 → 标准校验 → 预算预检 → 上传 → 记录。
func (e *Engine) Process(ctx context.Context, c watch.Candidate) (ledger.Record, error) {
	cfg := e.config()
	idx := cfg.FindRule(c.RuleID)
	if idx < 0 || !cfg.Rules[idx].Enabled {
		return ledger.Record{}, errors.New("规则不存在或已停用")
	}
	rule := cfg.Rules[idx]
	if strings.TrimSpace(rule.Workspace) == "" {
		return ledger.Record{}, errors.New("规则未选择目标项目")
	}
	staged, err := validate.Stage(c.SourcePath, e.stagingDir)
	if err != nil {
		return ledger.Record{}, err
	}
	cleanupStaged := func() { _ = os.Remove(staged.Path) }

	rec := ledger.Record{
		RuleID:     rule.ID,
		RuleName:   ruleName(rule),
		SourcePath: c.SourcePath,
		Size:       staged.Size,
		SHA256:     staged.SHA256,
		Workspace:  rule.Workspace,
		State:      ledger.Staged,
		StagedPath: staged.Path,
	}
	rec, err = e.record(rec)
	if err != nil {
		cleanupStaged()
		return ledger.Record{}, err
	}

	verdict, note := validate.Validate(staged.Path)
	switch verdict {
	case validate.Invalid:
		cleanupStaged()
		rec.State = ledger.Invalid
		rec.Error = note
		rec.StagedPath = ""
		rec, err = e.record(rec)
		if err == nil {
			e.emit("failed", rec)
		}
		return rec, err
	case validate.Unknown:
		rec.Note = note
	case validate.Incomplete:
		// 稳定判定后仍判定未写完：不进入终态，提示稍后重试。
		rec.State = ledger.Unknown
		rec.Error = note
		rec.Attempts++
		rec, err = e.record(rec)
		if err == nil {
			e.emit("unknown", rec)
		}
		return rec, err
	}

	rec.TargetPath = config.TargetName(staged.Name, staged.SHA256)

	tok, err := e.token()
	if err != nil {
		cleanupStaged()
		rec.State = ledger.FailedAuth
		rec.Error = "尚未登录或凭证失效"
		rec.StagedPath = ""
		rec, err = e.record(rec)
		if err == nil {
			e.emit("failed", rec)
		}
		return rec, err
	}
	client, err := upload.New(cfg.BaseURL, tok, e.httpClient)
	if err != nil {
		cleanupStaged()
		rec.State = ledger.FailedUpload
		rec.Error = err.Error()
		rec.StagedPath = ""
		rec, err = e.record(rec)
		if err == nil {
			e.emit("failed", rec)
		}
		return rec, err
	}
	maxBytes, err := client.Limits(ctx)
	if err != nil {
		return e.handlePreflightError(rec, staged, cleanupStaged, err)
	}
	if maxBytes > 0 && staged.Size > maxBytes {
		cleanupStaged()
		rec.State = ledger.FailedLimit
		rec.Error = fmt.Sprintf("文件大小 %d 超过上传上限 %d", staged.Size, maxBytes)
		rec.StagedPath = ""
		rec, err = e.record(rec)
		if err == nil {
			e.emit("failed", rec)
		}
		return rec, err
	}
	return e.uploadStaged(ctx, client, rec, staged)
}

func (e *Engine) handlePreflightError(rec ledger.Record, staged validate.Staged, cleanup func(), cause error) (ledger.Record, error) {
	if errors.Is(cause, upload.ErrUnauthorized) || errors.Is(cause, auth.ErrNotFound) {
		cleanup()
		rec.State = ledger.FailedAuth
		rec.Error = "登录凭证失效，请重新授权"
		rec.StagedPath = ""
		out, err := e.record(rec)
		if err == nil {
			e.emit("failed", out)
		}
		return out, err
	}
	// 预检未发出上传，可视为明确未上传的失败；暂存副本不再需要，清理后再重试源文件。
	cleanup()
	rec.State = ledger.FailedUpload
	rec.Error = cause.Error()
	rec.Attempts++
	rec.StagedPath = ""
	out, err := e.record(rec)
	if err == nil {
		e.emit("failed", out)
	}
	return out, err
}

func (e *Engine) uploadStaged(ctx context.Context, client *upload.Client, rec ledger.Record, staged validate.Staged) (ledger.Record, error) {
	f, err := os.Open(staged.Path)
	if err != nil {
		_ = os.Remove(staged.Path)
		rec.State = ledger.FailedUpload
		rec.Error = "暂存文件不可读: " + err.Error()
		rec.StagedPath = ""
		out, rerr := e.record(rec)
		if rerr == nil {
			e.emit("failed", out)
		}
		return out, rerr
	}
	rec.State = ledger.Uploading
	rec.Attempts++
	rec, err = e.record(rec)
	if err != nil {
		_ = f.Close()
		return ledger.Record{}, err
	}
	res, err := client.Upload(ctx, rec.Workspace, rec.TargetPath, f, staged.Size)
	_ = f.Close()
	if err != nil {
		rec.State = ledger.Unknown
		rec.Error = err.Error()
		out, rerr := e.record(rec)
		if rerr == nil {
			e.emit("unknown", out)
		}
		return out, rerr
	}
	switch res.Class {
	case upload.ClassUploaded:
		_ = os.Remove(staged.Path)
		rec.State = ledger.Uploaded
		rec.Error = ""
		rec.StagedPath = ""
		out, rerr := e.record(rec)
		if rerr == nil {
			e.emit("uploaded", out)
		}
		return out, rerr
	case upload.ClassExists:
		_ = os.Remove(staged.Path)
		rec.State = ledger.Exists
		rec.Error = ""
		rec.StagedPath = ""
		out, rerr := e.record(rec)
		if rerr == nil {
			e.emit("exists", out)
		}
		return out, rerr
	case upload.ClassUnauthorized:
		_ = os.Remove(staged.Path)
		rec.State = ledger.FailedAuth
		rec.Error = "登录凭证失效，请重新授权"
		rec.StagedPath = ""
		out, rerr := e.record(rec)
		if rerr == nil {
			e.emit("failed", out)
		}
		return out, rerr
	case upload.ClassTooLarge:
		_ = os.Remove(staged.Path)
		rec.State = ledger.FailedLimit
		rec.Error = res.Body
		rec.StagedPath = ""
		out, rerr := e.record(rec)
		if rerr == nil {
			e.emit("failed", out)
		}
		return out, rerr
	case upload.ClassInvalid:
		_ = os.Remove(staged.Path)
		rec.State = ledger.FailedUpload
		rec.Error = "服务端拒绝上传: " + res.Body
		rec.StagedPath = ""
		out, rerr := e.record(rec)
		if rerr == nil {
			e.emit("failed", out)
		}
		return out, rerr
	default:
		// 连接中断或 5xx：结果未知，不自动重发，保留暂存文件与目标路径供重试。
		rec.State = ledger.Unknown
		rec.Error = strings.TrimSpace(fmt.Sprintf("结果未知（HTTP %d） %s", res.Status, res.Body))
		out, rerr := e.record(rec)
		if rerr == nil {
			e.emit("unknown", out)
		}
		return out, rerr
	}
}

// Retry 重试一条记录：结果未知且暂存仍在时重传同一内容；否则按源文件重新处理。
func (e *Engine) Retry(ctx context.Context, id string) (ledger.Record, error) {
	rec, ok := e.ledger.ByID(id)
	if !ok {
		return ledger.Record{}, errors.New("记录不存在")
	}
	if rec.State == ledger.Unknown && rec.StagedPath != "" {
		if _, err := os.Stat(rec.StagedPath); err == nil {
			tok, terr := e.token()
			if terr != nil {
				rec.State = ledger.FailedAuth
				rec.Error = "尚未登录或凭证失效"
				out, rerr := e.record(rec)
				if rerr == nil {
					e.emit("failed", out)
				}
				return out, rerr
			}
			cfg := e.config()
			client, cerr := upload.New(cfg.BaseURL, tok, e.httpClient)
			if cerr != nil {
				return ledger.Record{}, cerr
			}
			staged := validate.Staged{Path: rec.StagedPath, Name: filepath.Base(rec.SourcePath), Size: rec.Size, SHA256: rec.SHA256}
			return e.uploadStaged(ctx, client, rec, staged)
		}
	}
	if rec.SourcePath == "" {
		return ledger.Record{}, errors.New("缺少源文件路径，无法重试")
	}
	c := watch.Candidate{RuleID: rec.RuleID, RuleName: rec.RuleName, SourcePath: rec.SourcePath, Size: rec.Size}
	return e.Process(ctx, c)
}

func ruleName(r config.Rule) string {
	if strings.TrimSpace(r.WatchDir) == "" {
		return r.ID
	}
	return filepath.Base(r.WatchDir)
}
