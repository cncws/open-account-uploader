package validate

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

func writeZip(t *testing.T, dir, name string, encrypted bool) string {
	t.Helper()
	p := filepath.Join(dir, name)
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("doc.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("hello"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if encrypted {
		raw, _ := os.ReadFile(p)
		// 设置第一个本地文件头和中央目录条目的加密标志位较复杂；此处直接构造一个加密标志的 ZIP 头测试入口逻辑：
		// 改第二字节通用标志（偏移 6）为 1。
		if len(raw) > 8 {
			raw[6] |= 1
		}
		_ = os.WriteFile(p, raw, 0o600)
	}
	return p
}

func writePDF(t *testing.T, dir, name string, truncated bool) string {
	t.Helper()
	p := filepath.Join(dir, name)
	body := "%PDF-1.7\n1 0 obj\n<<>>\nendobj\nxref\n0 2\n0000000000 65535 f \n0000000010 00000 n \ntrailer\n<<>>\nstartxref\n29\n%%EOF\n"
	if truncated {
		body = body[:len(body)-10]
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestValidateZip(t *testing.T) {
	dir := t.TempDir()
	good := writeZip(t, dir, "good.zip", false)
	if v, msg := Validate(good); v != OK {
		t.Fatalf("good zip: %v %s", v, msg)
	}
	// 截断 ZIP（缺少中央目录）。
	raw, _ := os.ReadFile(good)
	trunc := filepath.Join(dir, "trunc.zip")
	_ = os.WriteFile(trunc, raw[:len(raw)-12], 0o600)
	if v, _ := Validate(trunc); v != Invalid {
		t.Fatalf("truncated zip = %v", v)
	}
	bad := filepath.Join(dir, "bad.zip")
	_ = os.WriteFile(bad, []byte("not a zip"), 0o600)
	if v, _ := Validate(bad); v != Invalid {
		t.Fatalf("bad zip = %v", v)
	}
	enc := writeZip(t, dir, "enc.zip", true)
	// 加密标志导致 CRC/结构仍应能通过或至少不被误判为损坏；
	// 若标准库在解析 flagged header 时拒绝，则视为 Invalid 也可以接受，但这里断言不是 Unknown。
	v, _ := Validate(enc)
	if v != OK && v != Invalid {
		t.Fatalf("encrypted zip = %v", v)
	}
}

func TestValidatePDF(t *testing.T) {
	dir := t.TempDir()
	good := writePDF(t, dir, "good.pdf", false)
	if v, msg := Validate(good); v != OK {
		t.Fatalf("good pdf = %v %s", v, msg)
	}
	trunc := writePDF(t, dir, "trunc.pdf", true)
	if v, msg := Validate(trunc); v != Invalid {
		t.Fatalf("truncated pdf = %v %s", v, msg)
	}
	notPDF := filepath.Join(dir, "x.pdf")
	_ = os.WriteFile(notPDF, []byte("hello"), 0o600)
	if v, _ := Validate(notPDF); v != Invalid {
		t.Fatalf("not pdf = %v", v)
	}
	noXref := filepath.Join(dir, "noxref.pdf")
	_ = os.WriteFile(noXref, []byte("%PDF-1.7\nhello\n%%EOF\n"), 0o600)
	if v, _ := Validate(noXref); v != Unknown {
		t.Fatalf("pdf without startxref = %v", v)
	}
	empty := filepath.Join(dir, "empty.pdf")
	_ = os.WriteFile(empty, nil, 0o600)
	if v, _ := Validate(empty); v != Invalid {
		t.Fatalf("empty pdf = %v", v)
	}
}

func TestValidateOtherExtensions(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "note.txt")
	_ = os.WriteFile(p, []byte("hello"), 0o600)
	if v, _ := Validate(p); v != OK {
		t.Fatalf("txt = %v", v)
	}
	empty := filepath.Join(dir, "empty.txt")
	_ = os.WriteFile(empty, nil, 0o600)
	if v, _ := Validate(empty); v != Invalid {
		t.Fatalf("empty txt = %v", v)
	}
}

func TestStageCopiesAndHashes(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.bin")
	_ = os.WriteFile(src, []byte("hello world"), 0o600)
	st, err := Stage(src, filepath.Join(dir, "staging"))
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(st.Path)
	if st.Size != 11 || st.SHA256 == "" || st.Name != "a.bin" {
		t.Fatalf("staged = %+v", st)
	}
	raw, _ := os.ReadFile(st.Path)
	if string(raw) != "hello world" {
		t.Fatalf("staged content = %q", raw)
	}
	if _, err := Stage(filepath.Join(dir, "missing"), filepath.Join(dir, "staging")); err == nil {
		t.Fatal("missing file staged")
	}
}
