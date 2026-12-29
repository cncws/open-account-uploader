// Package auth 实现浏览器 + loopback PKCE 授权与个人 API key 存储。
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	// ErrNotFound 表示本地没有保存的凭证。
	ErrNotFound = errors.New("没有登录凭证")
	// ErrDenied 表示用户在授权页取消了授权。
	ErrDenied = errors.New("用户取消了授权")
	// ErrTimeout 表示等待浏览器授权超时。
	ErrTimeout = errors.New("等待浏览器授权超时")
)

var tokenPattern = regexp.MustCompile(`^sk_[A-Za-z0-9_-]{43}$`)

// Store 保存凭证字符串；Windows 上由系统凭据管理器实现。
type Store interface {
	Get(key string) (string, error)
	Set(key, value string) error
	Delete(key string) error
}

// Credential 是保存的授权记录。
type Credential struct {
	BaseURL     string `json:"base_url"`
	Token       string `json:"token"`
	Subject     string `json:"subject"`
	DisplayName string `json:"display_name,omitempty"`
}

// Identity 是 /authorization/me 返回的当前账号；DisplayName 可缺省，仅用于显示。
type Identity struct {
	Subject     string
	DisplayName string
}

// Manager 管理某个服务器地址的授权。
type Manager struct {
	baseURL      string
	store        Store
	http         *http.Client
	openBrowser  func(string) error
	timeout      time.Duration
	clientName   string
	callbackOnly bool

	mu     sync.Mutex
	loaded bool
	cached *Credential
}

// New 创建授权管理器。timeout 为等待浏览器授权的时间，0 表示 300 秒。
func New(baseURL string, store Store, httpClient *http.Client, openBrowser func(string) error) *Manager {
	if httpClient == nil {
		httpClient = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	base := strings.TrimSpace(baseURL)
	if base != "" && !strings.HasSuffix(base, "/") {
		base += "/"
	}
	return &Manager{
		baseURL:     base,
		store:       store,
		http:        httpClient,
		openBrowser: openBrowser,
		timeout:     300 * time.Second,
		clientName:  "开户文件上传助手",
	}
}

// SetTimeout 设置等待浏览器授权的时间。
func (m *Manager) SetTimeout(d time.Duration) { m.timeout = d }

// SetClientName 设置授权页显示的密钥名称。
func (m *Manager) SetClientName(name string) { m.clientName = name }

func (m *Manager) storeKey() string {
	sum := sha256.Sum256([]byte(m.baseURL))
	return "auth:" + hex.EncodeToString(sum[:8])
}

// Token 返回当前有效的令牌。
func (m *Manager) Token() (string, error) {
	cred, err := m.Credential()
	if err != nil {
		return "", err
	}
	return cred.Token, nil
}

// Credential 读取并校验本地凭证记录；同一进程内只访问一次系统凭据存储。
func (m *Manager) Credential() (Credential, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loaded {
		if m.cached == nil {
			return Credential{}, ErrNotFound
		}
		return *m.cached, nil
	}
	if m.store == nil {
		m.loaded = true
		return Credential{}, ErrNotFound
	}
	raw, err := m.store.Get(m.storeKey())
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			m.loaded = true
			return Credential{}, ErrNotFound
		}
		return Credential{}, fmt.Errorf("读取凭证失败: %w", err)
	}
	var cred Credential
	if err := json.Unmarshal([]byte(raw), &cred); err != nil {
		m.loaded = true
		return Credential{}, errors.New("本地凭证损坏")
	}
	if cred.BaseURL != m.baseURL || !tokenPattern.MatchString(cred.Token) || cred.Subject == "" {
		m.loaded = true
		return Credential{}, ErrNotFound
	}
	m.loaded = true
	m.cached = &cred
	return cred, nil
}

// Logout 删除本地凭证。
func (m *Manager) Logout() error {
	if m.store == nil {
		return nil
	}
	err := m.store.Delete(m.storeKey())
	if errors.Is(err, ErrNotFound) {
		err = nil
	}
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.loaded = true
	m.cached = nil
	m.mu.Unlock()
	return nil
}

// Me 用给定令牌验证授权主体；令牌为空时读取本地凭证。
func (m *Manager) Me(ctx context.Context, token string) (string, error) {
	id, err := m.Profile(ctx, token)
	return id.Subject, err
}

// Profile 读取当前账号的主体与可选展示名；令牌为空时读取本地凭证。
func (m *Manager) Profile(ctx context.Context, token string) (Identity, error) {
	if token == "" {
		var err error
		token, err = m.Token()
		if err != nil {
			return Identity{}, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.baseURL+"authorization/me", nil)
	if err != nil {
		return Identity{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := m.http.Do(req)
	if err != nil {
		return Identity{}, fmt.Errorf("验证登录失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return Identity{}, ErrNotFound
	default:
		return Identity{}, fmt.Errorf("验证登录失败（HTTP %d）: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var view struct {
		Subject     string `json:"subject"`
		DisplayName string `json:"display_name"`
	}
	if err := json.Unmarshal(raw, &view); err != nil || !validSubject(view.Subject) {
		return Identity{}, errors.New("服务端返回了非法身份")
	}
	display := strings.TrimSpace(view.DisplayName)
	if !validDisplayName(display) {
		display = ""
	}
	return Identity{Subject: view.Subject, DisplayName: display}, nil
}

// Refresh 读取最新账号信息，并把展示名写回本地凭证；旧服务端缺少展示名时保留主体。
// 凭证读取走进程内缓存，避免一次校验重复触发系统钥匙串授权。
func (m *Manager) Refresh(ctx context.Context) (Identity, error) {
	cred, err := m.Credential()
	if err != nil {
		return Identity{}, err
	}
	id, err := m.Profile(ctx, cred.Token)
	if err != nil {
		return Identity{}, err
	}
	if id.DisplayName != "" && cred.DisplayName != id.DisplayName {
		updated := cred
		updated.DisplayName = id.DisplayName
		if raw, merr := json.Marshal(updated); merr == nil {
			_ = m.store.Set(m.storeKey(), string(raw))
			m.mu.Lock()
			m.cached = &updated
			m.mu.Unlock()
		}
	}
	return id, nil
}

func validDisplayName(s string) bool {
	if s == "" || len(s) > 512 {
		return false
	}
	for _, r := range s {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}

func validSubject(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}

// Login 执行浏览器 + loopback PKCE 授权，成功后保存凭证。
func (m *Manager) Login(ctx context.Context) (Credential, error) {
	if m.baseURL == "" {
		return Credential{}, errors.New("请先填写服务器地址")
	}
	if err := checkBaseURL(m.baseURL); err != nil {
		return Credential{}, err
	}
	if m.openBrowser == nil {
		return Credential{}, errors.New("无法打开系统浏览器")
	}
	state, err := randomToken(32)
	if err != nil {
		return Credential{}, err
	}
	verifier, err := randomToken(32)
	if err != nil {
		return Credential{}, err
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return Credential{}, fmt.Errorf("无法启动本地回调监听: %w", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d/callback", port)

	type callbackResult struct {
		code string
		err  error
	}
	results := make(chan callbackResult, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		reply := func(status int, text string) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(text))
		}
		if r.Method != http.MethodGet || r.URL.Path != "/callback" || len(r.URL.RawQuery) > 2048 || r.Host != fmt.Sprintf("127.0.0.1:%d", port) {
			reply(http.StatusBadRequest, "回调非法")
			return
		}
		q := r.URL.Query()
		if len(q) < 2 || len(q) > 3 {
			reply(http.StatusBadRequest, "回调参数非法")
			return
		}
		for k := range q {
			if k != "state" && k != "code" && k != "error" {
				reply(http.StatusBadRequest, "回调参数非法")
				return
			}
		}
		if len(q["state"]) != 1 || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(state)) != 1 {
			reply(http.StatusBadRequest, "授权状态不匹配")
			return
		}
		if len(q["error"]) > 0 {
			if len(q["error"]) == 1 && q.Get("error") == "access_denied" && len(q["code"]) == 0 {
				reply(http.StatusOK, "已取消授权，可以关闭此页。")
				select {
				case results <- callbackResult{err: ErrDenied}:
				default:
				}
				return
			}
			reply(http.StatusBadRequest, "回调参数非法")
			return
		}
		if len(q["code"]) != 1 || q.Get("code") == "" || len(q["error"]) > 0 {
			reply(http.StatusBadRequest, "回调参数非法")
			return
		}
		reply(http.StatusOK, "授权完成，可以关闭此页。")
		select {
		case results <- callbackResult{code: q.Get("code")}:
		default:
		}
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()

	q := url.Values{}
	q.Set("redirect_uri", redirectURI)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	q.Set("name", m.clientName)
	authorizeURL := m.baseURL + "#/authorize?" + q.Encode()
	if err := m.openBrowser(authorizeURL); err != nil {
		return Credential{}, fmt.Errorf("无法打开系统浏览器: %w", err)
	}

	waitCtx := ctx
	var cancel context.CancelFunc
	if m.timeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, m.timeout)
		defer cancel()
	}
	var cb callbackResult
	select {
	case cb = <-results:
	case <-waitCtx.Done():
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			return Credential{}, ErrTimeout
		}
		return Credential{}, waitCtx.Err()
	}
	if cb.err != nil {
		return Credential{}, cb.err
	}

	body, _ := json.Marshal(map[string]string{
		"code":          cb.code,
		"code_verifier": verifier,
		"redirect_uri":  redirectURI,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.baseURL+"authorization/token", strings.NewReader(string(body)))
	if err != nil {
		return Credential{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.http.Do(req)
	if err != nil {
		return Credential{}, errors.New("密钥兑换结果未确认；请到密钥管理页核对并撤销未取得的密钥后再重新授权")
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode != http.StatusOK {
		return Credential{}, fmt.Errorf("授权码兑换被拒绝（HTTP %d）", resp.StatusCode)
	}
	var created struct {
		Token   string `json:"token"`
		Subject string `json:"subject"`
	}
	if err := json.Unmarshal(raw, &created); err != nil || !tokenPattern.MatchString(created.Token) || !validSubject(created.Subject) {
		return Credential{}, errors.New("授权响应非法")
	}
	profile, err := m.Profile(ctx, created.Token)
	if err != nil {
		return Credential{}, errors.New("新密钥验证失败，未保存凭证")
	}
	if profile.Subject != created.Subject {
		return Credential{}, errors.New("服务端返回的身份不一致，未保存凭证")
	}
	cred := Credential{BaseURL: m.baseURL, Token: created.Token, Subject: created.Subject, DisplayName: profile.DisplayName}
	rawCred, _ := json.Marshal(cred)
	if err := m.store.Set(m.storeKey(), string(rawCred)); err != nil {
		return Credential{}, fmt.Errorf("保存凭证失败: %w", err)
	}
	cached := cred
	m.mu.Lock()
	m.loaded = true
	m.cached = &cached
	m.mu.Unlock()
	return cred, nil
}

func checkBaseURL(base string) error {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("服务器地址非法")
	}
	return nil
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
