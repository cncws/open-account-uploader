package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memStore struct {
	mu   sync.Mutex
	data map[string]string
	gets int
	sets int
	dels int
}

func (m *memStore) Get(key string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gets++
	v, ok := m.data[key]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}
func (m *memStore) Set(key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sets++
	if m.data == nil {
		m.data = map[string]string{}
	}
	m.data[key] = value
	return nil
}
func (m *memStore) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dels++
	if _, ok := m.data[key]; !ok {
		return ErrNotFound
	}
	delete(m.data, key)
	return nil
}

func TestLoginPKCEAndCredentialRoundTrip(t *testing.T) {
	var gotVerifier, gotCode, gotRedirect string
	var authorizeURL string
	var displayName atomic.Value
	displayName.Store("张伟")
	token := "sk_" + strings.Repeat("a", 43)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorization/token":
			var body struct {
				Code         string `json:"code"`
				CodeVerifier string `json:"code_verifier"`
				RedirectURI  string `json:"redirect_uri"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotVerifier, gotCode, gotRedirect = body.CodeVerifier, body.Code, body.RedirectURI
			_, _ = w.Write([]byte(`{"token":"` + token + `","subject":"zhangwei","key":{"id":"k1","name":"n","preview":"sk_x","status":"active","expires_at":null,"revoked_at":null,"created_at":"2026-01-01T00:00:00Z"}}`))
		case "/authorization/me":
			if r.Header.Get("Authorization") != "Bearer "+token {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"subject":"zhangwei","display_name":"` + displayName.Load().(string) + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	store := &memStore{}
	open := func(raw string) error {
		authorizeURL = raw
		u, err := url.Parse(raw)
		if err != nil {
			return err
		}
		if u.Fragment == "" || !strings.HasPrefix(u.Fragment, "/authorize?") {
			t.Errorf("authorize fragment = %q", u.Fragment)
		}
		q := u.Query()
		_ = q
		fragQ, _ := url.ParseQuery(strings.TrimPrefix(u.Fragment, "/authorize?"))
		if fragQ.Get("code_challenge_method") != "S256" || len(fragQ.Get("code_challenge")) != 43 {
			t.Errorf("pkce params = %v", fragQ)
		}
		state := fragQ.Get("state")
		redirect := fragQ.Get("redirect_uri")
		go func() {
			resp, err := http.Get(redirect + "?code=code123&state=" + url.QueryEscape(state))
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	}
	m := New(srv.URL+"/", store, srv.Client(), open)
	m.SetTimeout(5 * time.Second)
	cred, err := m.Login(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cred.Subject != "zhangwei" || cred.DisplayName != "张伟" || cred.Token != token {
		t.Fatalf("cred = %+v", cred)
	}
	if gotCode != "code123" || gotVerifier == "" || gotRedirect == "" {
		t.Fatalf("exchange body = %q %q %q", gotCode, gotVerifier, gotRedirect)
	}
	if !strings.Contains(authorizeURL, "#/authorize?") {
		t.Fatalf("authorize url = %q", authorizeURL)
	}
	got, err := m.Token()
	if err != nil || got != token {
		t.Fatalf("token = %q, %v", got, err)
	}
	if subj, err := m.Me(context.Background(), ""); err != nil || subj != "zhangwei" {
		t.Fatalf("me = %q, %v", subj, err)
	}
	if id, err := m.Profile(context.Background(), ""); err != nil || id.Subject != "zhangwei" || id.DisplayName != "张伟" {
		t.Fatalf("profile = %+v, %v", id, err)
	}
	displayName.Store("李四")
	if id, err := m.Refresh(context.Background()); err != nil || id.DisplayName != "李四" {
		t.Fatalf("refresh = %+v, %v", id, err)
	}
	if saved, err := m.Credential(); err != nil || saved.DisplayName != "李四" {
		t.Fatalf("saved credential = %+v, %v", saved, err)
	}
	if err := m.Logout(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Token(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after logout err = %v", err)
	}
}

func TestProfileFallsBackWhenDisplayNameAbsentOrInvalid(t *testing.T) {
	token := "sk_" + strings.Repeat("b", 43)
	var payload atomic.Value
	payload.Store(`{"subject":"user:4"}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/authorization/me" || r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(payload.Load().(string)))
	}))
	defer srv.Close()
	m := New(srv.URL+"/", &memStore{}, srv.Client(), nil)
	id, err := m.Profile(context.Background(), token)
	if err != nil || id.Subject != "user:4" || id.DisplayName != "" {
		t.Fatalf("missing display name: %+v, %v", id, err)
	}
	payload.Store(`{"subject":"user:4","display_name":"bad\nname"}`)
	id, err = m.Profile(context.Background(), token)
	if err != nil || id.Subject != "user:4" || id.DisplayName != "" {
		t.Fatalf("invalid display name accepted: %+v, %v", id, err)
	}
	payload.Store(`{"subject":"user:4","display_name":"张三"}`)
	id, err = m.Profile(context.Background(), token)
	if err != nil || id.DisplayName != "张三" {
		t.Fatalf("display name: %+v, %v", id, err)
	}
}

func TestCredentialCachedAndRefreshSingleAccess(t *testing.T) {
	token := "sk_" + strings.Repeat("c", 43)
	display := atomic.Value{}
	display.Store("张三")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/authorization/me" || r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"subject":"user:4","display_name":"` + display.Load().(string) + `"}`))
	}))
	defer srv.Close()
	store := &memStore{}
	m := New(srv.URL+"/", store, srv.Client(), nil)
	raw, _ := json.Marshal(Credential{BaseURL: m.baseURL, Token: token, Subject: "user:4"})
	store.data = map[string]string{m.storeKey(): string(raw)}
	if _, err := m.Token(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Credential(); err != nil {
		t.Fatal(err)
	}
	if store.gets != 1 {
		t.Fatalf("credential read %d times, want 1", store.gets)
	}
	if id, err := m.Refresh(context.Background()); err != nil || id.DisplayName != "张三" {
		t.Fatalf("refresh = %+v, %v", id, err)
	}
	if store.gets != 1 || store.sets != 1 {
		t.Fatalf("after refresh gets=%d sets=%d", store.gets, store.sets)
	}
	// 展示名未变化时再次校验不应读写钥匙串。
	if _, err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if store.gets != 1 || store.sets != 1 {
		t.Fatalf("second refresh gets=%d sets=%d", store.gets, store.sets)
	}
	if saved, err := m.Credential(); err != nil || saved.DisplayName != "张三" {
		t.Fatalf("saved = %+v, %v", saved, err)
	}
	if err := m.Logout(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Token(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("after logout err = %v", err)
	}
}

func TestLoginDeniedAndBadState(t *testing.T) {
	store := &memStore{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	m := New(srv.URL+"/", store, srv.Client(), func(raw string) error {
		u, _ := url.Parse(raw)
		fragQ, _ := url.ParseQuery(strings.TrimPrefix(u.Fragment, "/authorize?"))
		redirect := fragQ.Get("redirect_uri")
		go func() {
			resp, err := http.Get(redirect + "?error=access_denied&state=" + url.QueryEscape(fragQ.Get("state")))
			if err == nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	})
	m.SetTimeout(3 * time.Second)
	if _, err := m.Login(context.Background()); !errors.Is(err, ErrDenied) {
		t.Fatalf("denied err = %v", err)
	}

	// 错误的 state 不得被接受，也不能完成登录。
	m2 := New(srv.URL+"/", store, srv.Client(), func(raw string) error {
		u, _ := url.Parse(raw)
		fragQ, _ := url.ParseQuery(strings.TrimPrefix(u.Fragment, "/authorize?"))
		redirect := fragQ.Get("redirect_uri")
		go func() {
			resp, _ := http.Get(redirect + "?code=abc&state=wrong")
			if resp != nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	})
	m2.SetTimeout(300 * time.Millisecond)
	if _, err := m2.Login(context.Background()); !errors.Is(err, ErrTimeout) {
		t.Fatalf("bad state err = %v", err)
	}
}

func TestCheckBaseURLAllowsHTTP(t *testing.T) {
	if err := checkBaseURL("http://pycordis.localserver.test/open-account/"); err != nil {
		t.Fatalf("internal http rejected: %v", err)
	}
	if err := checkBaseURL("http://example.com/"); err != nil {
		t.Fatalf("http rejected: %v", err)
	}
	for _, bad := range []string{"ftp://example.com/", "https://host/path?x=1", "https://host/path#frag", "not-a-url"} {
		if err := checkBaseURL(bad); err == nil {
			t.Fatalf("bad base accepted: %q", bad)
		}
	}
}
