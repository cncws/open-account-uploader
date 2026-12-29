// Package validate 负责暂存快照与标准完整性校验。
package validate

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Verdict 是格式校验的四种结果。
type Verdict string

const (
	OK         Verdict = "ok"
	Incomplete Verdict = "incomplete"
	Invalid    Verdict = "invalid"
	Unknown    Verdict = "unknown"
)

// ErrSourceChanged 表示复制期间源文件被修改，应稍后重试。
var ErrSourceChanged = errors.New("源文件在暂存期间发生变化")

// Staged 是一份已复制并计算摘要的暂存快照。
type Staged struct {
	Path   string
	Name   string
	Size   int64
	SHA256 string
}

// Stage 把 src 复制到 stagingDir 下，复制前后核对大小与修改时间，并计算 SHA-256。
// 后续校验和上传只操作暂存副本，保证校验与上传的是同一份字节。
func Stage(src, stagingDir string) (Staged, error) {
	before, err := os.Stat(src)
	if err != nil {
		return Staged{}, fmt.Errorf("读取源文件状态失败: %w", err)
	}
	if !before.Mode().IsRegular() {
		return Staged{}, fmt.Errorf("源路径不是普通文件: %s", src)
	}
	if err := os.MkdirAll(stagingDir, 0o700); err != nil {
		return Staged{}, fmt.Errorf("创建暂存目录失败: %w", err)
	}
	in, err := os.Open(src)
	if err != nil {
		return Staged{}, fmt.Errorf("打开源文件失败: %w", err)
	}
	defer in.Close()
	tmp, err := os.CreateTemp(stagingDir, "stage-*"+filepath.Ext(src))
	if err != nil {
		return Staged{}, fmt.Errorf("创建暂存文件失败: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, h), in)
	if err != nil {
		cleanup()
		return Staged{}, fmt.Errorf("复制到暂存失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return Staged{}, fmt.Errorf("同步暂存文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return Staged{}, fmt.Errorf("关闭暂存文件失败: %w", err)
	}
	after, err := os.Stat(src)
	if err != nil {
		_ = os.Remove(tmpName)
		return Staged{}, fmt.Errorf("重新读取源文件状态失败: %w", err)
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) || size != before.Size() {
		_ = os.Remove(tmpName)
		return Staged{}, ErrSourceChanged
	}
	return Staged{
		Path:   tmpName,
		Name:   filepath.Base(src),
		Size:   size,
		SHA256: hex.EncodeToString(h.Sum(nil)),
	}, nil
}

// Validate 按扩展名对文件做固定的「标准」完整性校验，不提供档位切换。
// 返回判定与可读说明。
func Validate(path string) (Verdict, string) {
	info, err := os.Stat(path)
	if err != nil {
		return Invalid, "无法读取文件: " + err.Error()
	}
	if info.Size() == 0 {
		return Invalid, "文件为空"
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".zip", ".docx", ".xlsx", ".pptx":
		return validateZip(path, info.Size())
	case ".pdf":
		return validatePDF(path, info.Size())
	default:
		return OK, ""
	}
}

func validateZip(path string, size int64) (Verdict, string) {
	f, err := os.Open(path)
	if err != nil {
		return Invalid, "无法打开压缩包: " + err.Error()
	}
	defer f.Close()
	zr, err := zip.NewReader(f, size)
	if err != nil {
		return Invalid, "压缩包结构不完整: " + err.Error()
	}
	for _, zf := range zr.File {
		if strings.TrimSpace(zf.Name) == "" {
			return Invalid, "压缩包包含空文件名条目"
		}
		// 加密条目无法读取内容，但其目录结构仍可检查。
		if zf.Flags&1 != 0 {
			continue
		}
		switch zf.Method {
		case zip.Store, zip.Deflate:
		default:
			return Unknown, fmt.Sprintf("不支持的压缩方式 %d: %s", zf.Method, zf.Name)
		}
		off, err := zf.DataOffset()
		if err != nil {
			return Invalid, "压缩包条目位置非法: " + err.Error()
		}
		if off < 0 || zf.CompressedSize64 > uint64(size) || uint64(off) > uint64(size)-zf.CompressedSize64 {
			return Invalid, "压缩包条目超出文件范围: " + zf.Name
		}
		rc, err := zf.Open()
		if err != nil {
			return Invalid, "压缩包条目无法打开: " + err.Error()
		}
		_ = rc.Close()
	}
	return OK, ""
}

var pdfObjHeader = regexp.MustCompile(`^\s*\d+\s+\d+\s+obj\b`)

func validatePDF(path string, size int64) (Verdict, string) {
	f, err := os.Open(path)
	if err != nil {
		return Invalid, "无法打开 PDF: " + err.Error()
	}
	defer f.Close()
	head := make([]byte, 8)
	n, _ := f.Read(head)
	if n < 5 || string(head[:5]) != "%PDF-" {
		return Invalid, "不是 PDF 文件（缺少 %PDF- 文件头）"
	}
	tailLen := int64(4096)
	if tailLen > size {
		tailLen = size
	}
	tail := make([]byte, tailLen)
	if _, err := f.ReadAt(tail, size-tailLen); err != nil && !errors.Is(err, io.EOF) {
		return Invalid, "读取 PDF 尾部失败: " + err.Error()
	}
	text := string(tail)
	if !strings.Contains(text, "%%EOF") {
		return Invalid, "PDF 文件不完整：缺少文件尾 %%EOF"
	}
	idx := strings.LastIndex(text, "startxref")
	if idx < 0 {
		return Unknown, "PDF 缺少 startxref，无法判断交叉引用结构"
	}
	rest := strings.TrimSpace(text[idx+len("startxref"):])
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return Unknown, "PDF 的 startxref 缺少偏移值"
	}
	offset, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || offset < 0 || offset >= size {
		return Invalid, "PDF 的 startxref 指针非法"
	}
	probe := make([]byte, 32)
	probeN, _ := f.ReadAt(probe, offset)
	headAt := strings.TrimSpace(string(probe[:probeN]))
	if strings.HasPrefix(headAt, "xref") {
		return OK, ""
	}
	if pdfObjHeader.MatchString(headAt) {
		// 交叉引用流：对象头在偏移处，进一步内容由下游解析器处理。
		return OK, ""
	}
	return Unknown, "PDF 交叉引用表位置无法确认"
}
