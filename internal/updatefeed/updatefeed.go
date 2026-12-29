// Package updatefeed 实现可切换镜像/官方源的 mygo.UpdateSource。
package updatefeed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
)

const (
	// MirrorBase 是 gh-proxy.org 的 URL 前缀格式：在完整 GitHub URL 前加它。
	MirrorBase = "https://gh-proxy.org/"

	maxManifestBytes = 1 << 20
)

// Source 实现 mygo.UpdateSource：按配置在镜像与 GitHub 官方源之间选择下载更新清单和资产。
type Source struct {
	repo     string
	mode     string // config.UpdateSourceMirror 或 config.UpdateSourceGitHub
	target   string
	client   *http.Client
	github   string // 默认 https://github.com，可替换用于测试
	mirror   string // 默认 MirrorBase，可替换用于测试
	mu       sync.Mutex
	sizes    map[string]int64
	lastRepo string
}

// Options 配置 Source。
type Options struct {
	Repo   string
	Mode   string // "mirror" 或 "github"
	Target string // 默认 runtime.GOOS+"-"+runtime.GOARCH
	Client *http.Client
}

// New 创建 Source。
func New(opts Options) *Source {
	target := opts.Target
	if target == "" {
		target = runtime.GOOS + "-" + runtime.GOARCH
	}
	mode := opts.Mode
	if mode != "github" {
		mode = "mirror"
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &Source{
		repo:   strings.Trim(opts.Repo, "/"),
		mode:   mode,
		target: target,
		client: client,
		github: "https://github.com",
		mirror: MirrorBase,
		sizes:  map[string]int64{},
	}
}

// SetMode 更新下载来源模式；不必重建实例。
func (s *Source) SetMode(mode string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if mode == "github" {
		s.mode = "github"
	} else {
		s.mode = "mirror"
	}
}

// Mode 返回当前下载来源模式。
func (s *Source) Mode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}

// SetEndpoints 供测试替换 GitHub 与镜像前缀。
func (s *Source) SetEndpoints(github, mirror string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.github = strings.TrimSuffix(github, "/")
	s.mirror = mirror
}

// Manifest 读取当前平台的更新清单。首版只支持稳定版（prereleases=false）。
func (s *Source) Manifest(ctx context.Context, prereleases bool) (io.ReadCloser, error) {
	if prereleases {
		return nil, errors.New("当前版本只支持稳定版更新")
	}
	if s.repo == "" {
		return nil, errors.New("未配置更新仓库")
	}
	manifestURL := fmt.Sprintf("%s/%s/releases/latest/download/update-%s.json", s.github, s.repo, s.target)
	urls := s.candidateURLs(manifestURL)
	var errs []string
	for _, u := range urls {
		raw, err := s.getManifest(ctx, u)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		sizes := parseSizes(raw)
		s.mu.Lock()
		s.sizes = sizes
		s.mu.Unlock()
		return io.NopCloser(bytes.NewReader(raw)), nil
	}
	return nil, fmt.Errorf("读取更新清单失败: %s", strings.Join(errs, "; "))
}

func (s *Source) getManifest(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "open-account-uploader-updater")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", rawURL, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxManifestBytes {
		return nil, errors.New("更新清单超过 1 MiB 限制")
	}
	if !json.Valid(raw) {
		return nil, errors.New("更新清单不是合法 JSON")
	}
	return raw, nil
}

// Open 按当前来源模式打开清单里的资产 URL；镜像失败或大小不符时回退官方直链。
func (s *Source) Open(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	urls := s.candidateURLs(rawURL)
	s.mu.Lock()
	want := s.sizes[rawURL]
	s.mu.Unlock()
	var errs []string
	for _, u := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		req.Header.Set("User-Agent", "open-account-uploader-updater")
		resp, err := s.client.Do(req)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if resp.StatusCode != http.StatusOK {
			errs = append(errs, fmt.Sprintf("%s: HTTP %d", u, resp.StatusCode))
			_ = resp.Body.Close()
			continue
		}
		if want > 0 && resp.ContentLength >= 0 && resp.ContentLength != want {
			errs = append(errs, fmt.Sprintf("%s: 大小不符", u))
			_ = resp.Body.Close()
			continue
		}
		return resp.Body, nil
	}
	return nil, fmt.Errorf("下载更新文件失败: %s", strings.Join(errs, "; "))
}

func (s *Source) candidateURLs(rawURL string) []string {
	s.mu.Lock()
	mode, mirror := s.mode, s.mirror
	s.mu.Unlock()
	if mode == "github" {
		return []string{rawURL}
	}
	return []string{strings.TrimSuffix(mirror, "/") + "/" + rawURL, rawURL}
}

func parseSizes(raw []byte) map[string]int64 {
	out := map[string]int64{}
	var m struct {
		URL    string `json:"url"`
		Size   int64  `json:"size"`
		Deltas []struct {
			URL  string `json:"url"`
			Size int64  `json:"size"`
		} `json:"deltas"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return out
	}
	if m.URL != "" && m.Size > 0 {
		out[m.URL] = m.Size
	}
	for _, d := range m.Deltas {
		if d.URL != "" && d.Size > 0 {
			out[d.URL] = d.Size
		}
	}
	return out
}
