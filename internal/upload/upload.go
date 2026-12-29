// Package upload 封装服务端文件上传 HTTP 契约。
package upload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Class 是一次上传的结果分类。
type Class string

const (
	ClassUploaded     Class = "uploaded"
	ClassExists       Class = "exists"
	ClassUnauthorized Class = "unauthorized"
	ClassTooLarge     Class = "too_large"
	ClassInvalid      Class = "invalid"
	ClassUnknown      Class = "unknown"
)

const maxErrorBody = 64 * 1024

var (
	// ErrUnauthorized 表示预检返回 401。
	ErrUnauthorized = errors.New("登录凭证失效或未授权")
	// ErrNoToken 表示尚未登录。
	ErrNoToken = errors.New("尚未登录")
)

// Result 是一次上传的结果。
type Result struct {
	Class  Class
	Status int
	Body   string
}

// Client 访问目标应用的 /fs/upload 与 /fs/upload/limits。
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// New 创建客户端。baseURL 可带部署前缀（如 /open-account/），不可带查询串或片段。
func New(baseURL, token string, httpClient *http.Client) (*Client, error) {
	base := strings.TrimSpace(baseURL)
	if base == "" {
		return nil, errors.New("服务器地址不能为空")
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("服务器地址非法: %q", baseURL)
	}
	if u.User != nil {
		return nil, errors.New("服务器地址不能携带凭据")
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	if httpClient == nil {
		httpClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &Client{baseURL: base, token: token, http: httpClient}, nil
}

// WithToken 返回使用新令牌的客户端副本。
func (c *Client) WithToken(token string) *Client {
	cp := *c
	cp.token = token
	return &cp
}

func (c *Client) endpoint(rel string) string {
	return c.baseURL + strings.TrimPrefix(rel, "/")
}

// Limits 读取单文件上传生效上限。
func (c *Client) Limits(ctx context.Context) (int64, error) {
	if c.token == "" {
		return 0, ErrNoToken
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint("fs/upload/limits"), nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("读取上传上限失败: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if err != nil {
		return 0, fmt.Errorf("读取上传上限响应失败: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return 0, ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("读取上传上限失败（HTTP %d）: %s", resp.StatusCode, snippet(raw))
	}
	var view struct {
		MaxBytes int64 `json:"max_bytes"`
	}
	if err := json.Unmarshal(raw, &view); err != nil || view.MaxBytes <= 0 {
		return 0, errors.New("上传上限响应非法")
	}
	return view.MaxBytes, nil
}

// Projects 读取本人已登记项目路径（/fs/projects）。
func (c *Client) Projects(ctx context.Context) ([]string, error) {
	if c.token == "" {
		return nil, ErrNoToken
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint("fs/projects"), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("读取项目列表失败: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024))
	if err != nil {
		return nil, fmt.Errorf("读取项目列表响应失败: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("读取项目列表失败（HTTP %d）: %s", resp.StatusCode, snippet(raw))
	}
	var rows []struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, errors.New("项目列表响应非法")
	}
	out := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.Path != "" {
			out = append(out, row.Path)
		}
	}
	return out, nil
}

// Upload 把 file 的 size 字节流式上传到 workspace 下的 path。
// 不自动重试；网络中断或 5xx 返回 ClassUnknown，由调用方记录结果未知。
func (c *Client) Upload(ctx context.Context, workspace, path string, file *os.File, size int64) (Result, error) {
	if c.token == "" {
		return Result{Class: ClassUnauthorized}, ErrNoToken
	}
	if workspace == "" {
		return Result{}, errors.New("目标项目不能为空")
	}
	if path == "" || strings.Contains(path, "\\") {
		return Result{}, errors.New("上传路径须为非空 POSIX 相对路径")
	}
	q := url.Values{}
	q.Set("workspace", workspace)
	q.Set("path", path)
	target := c.endpoint("fs/upload") + "?" + q.Encode()
	body := io.NewSectionReader(file, 0, size)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, body)
	if err != nil {
		return Result{}, err
	}
	req.ContentLength = size
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.http.Do(req)
	if err != nil {
		return Result{Class: ClassUnknown, Body: err.Error()}, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	res := Result{Status: resp.StatusCode, Body: snippet(raw)}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		res.Class = ClassUploaded
	case resp.StatusCode == http.StatusConflict:
		res.Class = ClassExists
	case resp.StatusCode == http.StatusUnauthorized:
		res.Class = ClassUnauthorized
	case resp.StatusCode == http.StatusRequestEntityTooLarge:
		res.Class = ClassTooLarge
	case resp.StatusCode >= 400 && resp.StatusCode < 500:
		res.Class = ClassInvalid
	default:
		res.Class = ClassUnknown
	}
	return res, nil
}

func snippet(raw []byte) string {
	s := strings.TrimSpace(string(raw))
	if len(s) > 512 {
		s = s[:512]
	}
	return s
}
