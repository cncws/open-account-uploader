// Package task 调用 Cordis 的项目列表、模型目录与一次性任务创建接口。
package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// TaskTimezone 是创建一次性任务时使用并展示的 IANA 时区。
const TaskTimezone = "Asia/Shanghai"

const maxErrorBody = 64 * 1024

// Project 是 /fs/projects 返回的已登记项目及默认模型设置。
type Project struct {
	Path     string `json:"path"`
	Model    string `json:"model"`
	Thinking string `json:"thinking"`
}

// Client 访问目标 Cordis 应用的 HTTP 接口。
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// New 创建任务客户端；baseURL 可带部署前缀，不可带查询串或片段。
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

func (c *Client) endpoint(rel string) string { return c.baseURL + strings.TrimPrefix(rel, "/") }

func (c *Client) getJSON(ctx context.Context, rel string, out any) error {
	if c.token == "" {
		return errors.New("尚未登录")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint(rel), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("读取响应失败: %w", err)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return errors.New("登录凭证失效，请重新授权")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("请求失败（HTTP %d）: %s", resp.StatusCode, snippet(raw))
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("响应格式非法")
	}
	return nil
}

// Projects 读取本人已登记项目列表。
func (c *Client) Projects(ctx context.Context) ([]Project, error) {
	var out []Project
	if err := c.getJSON(ctx, "fs/projects", &out); err != nil {
		return nil, fmt.Errorf("读取项目列表失败: %w", err)
	}
	return out, nil
}

// Models 读取服务器可用模型 ID（全形式路由键），保持服务器顺序。
func (c *Client) Models(ctx context.Context) ([]string, error) {
	var view struct {
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	if err := c.getJSON(ctx, "llm/models", &view); err != nil {
		return nil, fmt.Errorf("读取模型列表失败: %w", err)
	}
	out := make([]string, 0, len(view.Models))
	for _, m := range view.Models {
		if id := strings.TrimSpace(m.ID); id != "" {
			out = append(out, id)
		}
	}
	return out, nil
}

// CreateOnce 创建一个立即到期的一次性任务，返回任务 ID。
// 不自动重试；网络错误可能表示任务已创建，结果需要到任务面板核对。
func (c *Client) CreateOnce(ctx context.Context, workspace, title, prompt, model, thinking string, runAt time.Time) (string, error) {
	if c.token == "" {
		return "", errors.New("尚未登录")
	}
	if strings.TrimSpace(workspace) == "" {
		return "", errors.New("任务必须绑定已登记项目")
	}
	if strings.TrimSpace(model) == "" {
		return "", errors.New("缺少任务模型")
	}
	body := struct {
		Workspace     string `json:"workspace"`
		Title         string `json:"title"`
		Prompt        string `json:"prompt"`
		Model         string `json:"model"`
		ThinkingLevel string `json:"thinking_level,omitempty"`
		ScheduleKind  string `json:"schedule_kind"`
		RunAt         string `json:"run_at"`
		Timezone      string `json:"timezone"`
		Enabled       bool   `json:"enabled"`
	}{
		Workspace: workspace, Title: title, Prompt: prompt, Model: model, ThinkingLevel: thinking,
		ScheduleKind: "once", RunAt: runAt.UTC().Format(time.RFC3339), Timezone: TaskTimezone, Enabled: true,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("tasks"), strings.NewReader(string(raw)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("创建任务结果未确认，请到任务面板核对: %w", err)
	}
	defer resp.Body.Close()
	reply, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if resp.StatusCode != http.StatusCreated {
		if resp.StatusCode == http.StatusUnauthorized {
			return "", errors.New("登录凭证失效，请重新授权")
		}
		return "", fmt.Errorf("创建任务失败（HTTP %d）: %s", resp.StatusCode, snippet(reply))
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(reply, &created); err != nil || strings.TrimSpace(created.ID) == "" {
		return "", errors.New("任务创建响应非法，请到任务面板核对是否已创建")
	}
	return created.ID, nil
}

// BuildPrompt 生成固定的一次性任务提示词。
func BuildPrompt(workspace, employeeID string) string {
	return fmt.Sprintf("处理文件夹 %s 中的开户文件，处理完成后通过咚咚通知用户工号 %s。", workspace, employeeID)
}

// Title 生成任务标题，并按接口上限截断到 128 个字符。
func Title(workspace string) string {
	runes := []rune("处理开户文件 - " + workspace)
	if len(runes) > 128 {
		return string(runes[:128])
	}
	return string(runes)
}

func snippet(raw []byte) string {
	var view struct {
		Detail string `json:"detail"`
	}
	if json.Unmarshal(raw, &view) == nil && strings.TrimSpace(view.Detail) != "" {
		return view.Detail
	}
	s := strings.TrimSpace(string(raw))
	runes := []rune(s)
	if len(runes) > 200 {
		s = string(runes[:200]) + "…"
	}
	return s
}
