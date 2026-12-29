package upload

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL+"/open-account/", "sk_test", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func writeTemp(t *testing.T, content string) (*os.File, int64) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "a.pdf")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f, int64(len(content))
}

func TestLimitsAndProjects(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk_test" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/open-account/fs/upload/limits":
			_, _ = w.Write([]byte(`{"max_bytes":12345}`))
		case "/open-account/fs/projects":
			_, _ = w.Write([]byte(`[{"path":"丙项目"},{"path":"乙项目"}]`))
		default:
			http.NotFound(w, r)
		}
	})
	got, err := c.Limits(context.Background())
	if err != nil || got != 12345 {
		t.Fatalf("limits = %d, %v", got, err)
	}
	projects, err := c.Projects(context.Background())
	if err != nil || strings.Join(projects, ",") != "丙项目,乙项目" {
		t.Fatalf("projects = %v, %v", projects, err)
	}
}

func TestUploadClasses(t *testing.T) {
	cases := []struct {
		status int
		want   Class
	}{
		{http.StatusCreated, ClassUploaded},
		{http.StatusConflict, ClassExists},
		{http.StatusUnauthorized, ClassUnauthorized},
		{http.StatusRequestEntityTooLarge, ClassTooLarge},
		{http.StatusUnprocessableEntity, ClassInvalid},
		{http.StatusBadGateway, ClassUnknown},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			var gotPath, gotQuery string
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/open-account/fs/upload" {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				gotPath = r.URL.Path
				gotQuery = r.URL.RawQuery
				if r.ContentLength <= 0 {
					t.Errorf("content length = %d", r.ContentLength)
				}
				body, _ := io_ReadAll(r.Body)
				if string(body) != "hello" {
					t.Errorf("body = %q", body)
				}
				w.WriteHeader(tc.status)
			})
			f, size := writeTemp(t, "hello")
			res, err := c.Upload(context.Background(), "丙项目", "材料收件箱/a-1.pdf", f, size)
			if err != nil {
				t.Fatal(err)
			}
			if res.Class != tc.want {
				t.Fatalf("class = %s, want %s", res.Class, tc.want)
			}
			if !strings.Contains(gotQuery, "workspace=") || !strings.Contains(gotQuery, "path=") {
				t.Fatalf("query = %q", gotQuery)
			}
			_ = gotPath
		})
	}
}

func TestUploadNetworkErrorIsUnknown(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Fatal("no hijacker")
		}
		conn, _, _ := hj.Hijack()
		_ = conn.Close()
	})
	f, size := writeTemp(t, "hello")
	res, err := c.Upload(context.Background(), "p", "a-1.pdf", f, size)
	if err != nil {
		t.Fatal(err)
	}
	if res.Class != ClassUnknown {
		t.Fatalf("class = %s, want unknown", res.Class)
	}
}

func TestUnauthorizedAndNoToken(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	if _, err := c.Limits(context.Background()); err != ErrUnauthorized {
		t.Fatalf("limits err = %v", err)
	}
	empty := c.WithToken("")
	if _, err := empty.Limits(context.Background()); err != ErrNoToken {
		t.Fatalf("empty token err = %v", err)
	}
}

func io_ReadAll(r interface{ Read([]byte) (int, error) }) ([]byte, error) {
	var out []byte
	buf := make([]byte, 1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			out = append(out, buf[:n]...)
		}
		if err != nil {
			return out, nil
		}
	}
}
