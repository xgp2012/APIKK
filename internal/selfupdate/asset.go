package selfupdate

// 发布产物命名、解包与校验。
//
// 命名约定（与 .github/workflows/release.yml 保持一致）：
//
//	gatehub_<ver>_<linux|darwin>_<amd64|arm64>.tar.gz
//	gatehub_<ver>_windows_<amd64|arm64>.zip
//	SHA256SUMS                     （文本：<hex>  <文件名>）
//	install.sh                     （一键安装脚本，随发布附带）

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
)

// BinaryName 平台对应的可执行文件名。
func BinaryName(goos string) string {
	if goos == "windows" {
		return "gatehub.exe"
	}
	return "gatehub"
}

// AssetName 发布产物名（version 不带 v）。
func AssetName(version Version, goos, goarch string) string {
	ver := version.String()
	if goos == "windows" {
		return fmt.Sprintf("gatehub_%s_windows_%s.zip", ver, goarch)
	}
	return fmt.Sprintf("gatehub_%s_%s_%s.tar.gz", ver, goos, goarch)
}

// ChecksumsAssetName 校验和文件名。
const ChecksumsAssetName = "SHA256SUMS"

// extractBinary 从发布产物里取出可执行文件字节。
// 同时接受 tar.gz / zip / 裸二进制（自建镜像时可以只放二进制，省一层解包）。
func extractBinary(archive []byte, goos string) ([]byte, error) {
	target := BinaryName(goos)
	switch {
	case len(archive) >= 2 && archive[0] == 0x1f && archive[1] == 0x8b: // gzip
		return extractTarGz(archive, target)
	case len(archive) >= 4 && bytes.Equal(archive[:4], []byte{'P', 'K', 0x03, 0x04}): // zip
		return extractZip(archive, target)
	case looksLikeExecutable(archive, goos):
		return archive, nil
	default:
		return nil, fmt.Errorf("发布产物格式无法识别（支持 tar.gz / zip / 裸二进制）")
	}
}

func looksLikeExecutable(b []byte, goos string) bool {
	if len(b) < 4 {
		return false
	}
	if goos == "windows" {
		return b[0] == 'M' && b[1] == 'Z'
	}
	return bytes.Equal(b[:4], []byte{0x7f, 'E', 'L', 'F'}) || // linux
		bytes.Equal(b[:4], []byte{0xcf, 0xfa, 0xed, 0xfe}) || // mach-o 64
		bytes.Equal(b[:4], []byte{0xce, 0xfa, 0xed, 0xfe})
}

func extractTarGz(archive []byte, target string) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("解压 tar.gz 失败: %w", err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取 tar 失败: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if baseName(hdr.Name) != target {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return nil, fmt.Errorf("读取 %s 失败: %w", hdr.Name, err)
		}
		return b, nil
	}
	return nil, fmt.Errorf("产物里没有 %s", target)
}

func extractZip(archive []byte, target string) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, fmt.Errorf("解压 zip 失败: %w", err)
	}
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || baseName(f.Name) != target {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("读取 %s 失败: %w", f.Name, err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, fmt.Errorf("读取 %s 失败: %w", f.Name, err)
		}
		return b, nil
	}
	return nil, fmt.Errorf("产物里没有 %s", target)
}

func baseName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		return name[i+1:]
	}
	return name
}

// ParseChecksums 解析 SHA256SUMS（兼容 "hash  file" 与 "hash *file"、忽略空行/注释）。
func ParseChecksums(text []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(text), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		out[strings.TrimPrefix(name, "./")] = strings.ToLower(fields[0])
	}
	return out
}

// SHA256Hex 计算十六进制摘要。
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// VerifySHA256 校验摘要；want 支持 "sha256:<hex>" 与裸 hex。
func VerifySHA256(data []byte, want string) error {
	want = strings.ToLower(strings.TrimSpace(want))
	want = strings.TrimPrefix(want, "sha256:")
	if want == "" {
		return fmt.Errorf("缺少期望的 SHA256（拒绝在无校验信息时更新）")
	}
	got := SHA256Hex(data)
	if got != want {
		return fmt.Errorf("SHA256 校验失败：期望 %s，实际 %s", want, got)
	}
	return nil
}
