package updatefeed

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMirrorFirstThenFallback(t *testing.T) {
	archive := []byte("archive-bytes")
	var mirrorRequests atomic.Int32
	var githubRequests atomic.Int32

	// GitHub 官方源（作为 github 基地址），路径与真实 GitHub 一致。
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		githubRequests.Add(1)
		switch {
		case strings.HasSuffix(r.URL.Path, "update-windows-amd64.json"):
			_, _ = w.Write([]byte(`{"version":"0.2.0","url":"` + "https://github.com/o/r/releases/download/v0.2.0/app.tar.gz" + `","size":13}`))
		case strings.HasSuffix(r.URL.Path, "app.tar.gz"):
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()

	// 镜像服务器：路径包含完整 GitHub URL，首次失败后测试回退。
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorRequests.Add(1)
		if strings.Contains(r.URL.Path, "update-windows-amd64.json") {
			// 返回 HTML，模拟镜像返回错误页。
			_, _ = w.Write([]byte("<html>blocked</html>"))
			return
		}
		http.Error(w, "down", http.StatusBadGateway)
	}))
	defer mirror.Close()

	s := New(Options{Repo: "o/r", Mode: "mirror", Target: "windows-amd64"})
	s.SetEndpoints(gh.URL, mirror.URL+"/")
	// 清单 URL 由 github 基地址拼出；直接服务器路径不含 github.com，测试时替换 URL 关键前缀即可。
	// 用 github 基地址生成的 URL 走镜像失败 → 直链成功。
	rc, err := s.Manifest(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !strings.Contains(string(raw), `"version":"0.2.0"`) {
		t.Fatalf("manifest = %s", raw)
	}
	if mirrorRequests.Load() == 0 || githubRequests.Load() == 0 {
		t.Fatalf("requests mirror=%d github=%d", mirrorRequests.Load(), githubRequests.Load())
	}
	if s.sizes["https://github.com/o/r/releases/download/v0.2.0/app.tar.gz"] != 13 {
		t.Fatalf("sizes = %v", s.sizes)
	}
}

func TestOfficialModeSkipsMirror(t *testing.T) {
	var mirrorRequests atomic.Int32
	var ghRequests atomic.Int32
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ghRequests.Add(1)
		if strings.HasSuffix(r.URL.Path, "update-windows-amd64.json") {
			_, _ = w.Write([]byte(`{"version":"0.2.0","url":"https://github.com/o/r/releases/download/v0.2.0/app.tar.gz","size":1}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer gh.Close()
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorRequests.Add(1)
		http.Error(w, "should not happen", http.StatusInternalServerError)
	}))
	defer mirror.Close()
	s := New(Options{Repo: "o/r", Mode: "github", Target: "windows-amd64"})
	s.SetEndpoints(gh.URL, mirror.URL+"/")
	rc, err := s.Manifest(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	if mirrorRequests.Load() != 0 || ghRequests.Load() != 1 {
		t.Fatalf("mirror=%d github=%d", mirrorRequests.Load(), ghRequests.Load())
	}
}

func TestOpenRejectsWrongContentLengthAndFallsBack(t *testing.T) {
	archive := "expected-bytes" // len 14
	var mirrorHits atomic.Int32
	var ghHits atomic.Int32
	assetURL := "https://github.com/o/r/releases/download/v0.2.0/app.tar.gz"
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ghHits.Add(1)
		if strings.HasSuffix(r.URL.Path, "update-windows-amd64.json") {
			fmt.Fprintf(w, `{"version":"0.2.0","url":"%s","size":14}`, assetURL)
			return
		}
		_, _ = w.Write([]byte(archive))
	}))
	defer gh.Close()
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.Add(1)
		if strings.Contains(r.URL.Path, "update-windows-amd64.json") {
			fmt.Fprintf(w, `{"version":"0.2.0","url":"%s","size":14}`, assetURL)
			return
		}
		// 大小不符（写少一点）
		_, _ = w.Write([]byte("wrong"))
	}))
	defer mirror.Close()
	s := New(Options{Repo: "o/r", Mode: "mirror", Target: "windows-amd64"})
	s.SetEndpoints(gh.URL, mirror.URL+"/")
	rc, err := s.Manifest(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	// Open 的 rawURL 用 manifest 里的原 URL；候选是 mirror + rawURL 和 rawURL。
	// 使用测试端点的 gh URL 替代真实 github URL 以便直链命中服务器。
	alt := gh.URL + "/o/r/releases/download/v0.2.0/app.tar.gz"
	// 手动把 sizes 指向 alt，验证大小不符回退。
	s.mu.Lock()
	s.sizes[alt] = 14
	s.mu.Unlock()
	body, err := s.Open(context.Background(), alt)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(body)
	_ = body.Close()
	if string(raw) != archive {
		t.Fatalf("body = %q", raw)
	}
	if mirrorHits.Load() < 2 || ghHits.Load() < 1 {
		t.Fatalf("hits mirror=%d github=%d", mirrorHits.Load(), ghHits.Load())
	}
}

func TestPrereleasesUnsupported(t *testing.T) {
	s := New(Options{Repo: "o/r", Mode: "mirror", Target: "windows-amd64"})
	if _, err := s.Manifest(context.Background(), true); err == nil {
		t.Fatal("prerelease manifest accepted")
	}
}
