package library

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/Hana-ame/peerdrive/core"
)

const maxEntryPath = 1024

// validName: ^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$
func validName(name string) bool {
	if len(name) < 1 || len(name) > 64 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		alnum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 {
			if !alnum {
				return false
			}
			continue
		}
		if !alnum && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func validEntryPath(p string) error {
	if p == "" {
		return core.E(core.ErrBadRequest, "library: empty entry path")
	}
	if len(p) > maxEntryPath {
		return core.E(core.ErrBadRequest, "library: entry path too long")
	}
	if strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return core.E(core.ErrBadRequest, "library: entry path must be relative without trailing slash")
	}
	if strings.Contains(p, "//") {
		return core.E(core.ErrBadRequest, "library: empty path segment")
	}
	for _, seg := range strings.Split(p, "/") {
		if err := validateSegment(seg); err != nil {
			return err
		}
	}
	return nil
}

func validateSegment(seg string) error {
	if seg == "" || seg == "." || seg == ".." {
		return core.E(core.ErrBadRequest, "library: invalid path segment %q", seg)
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if c < 0x20 || c == 0x7f {
			return core.E(core.ErrBadRequest, "library: control character in path")
		}
		switch c {
		case '<', '>', ':', '"', '|', '?', '*', '\\':
			return core.E(core.ErrBadRequest, "library: forbidden character %q in path", string(c))
		}
	}
	if strings.HasSuffix(seg, " ") || strings.HasSuffix(seg, ".") {
		return core.E(core.ErrBadRequest, "library: path segment ends with space or dot: %q", seg)
	}
	if isReservedName(seg) {
		return core.E(core.ErrBadRequest, "library: reserved Windows name %q", seg)
	}
	if isShortName(seg) {
		return core.E(core.ErrBadRequest, "library: 8.3 short name %q", seg)
	}
	return nil
}

// isReservedName: CON PRN AUX NUL COM1-9 LPT1-9（忽略大小写；带扩展名也算，如 con.txt）。
func isReservedName(seg string) bool {
	base := seg
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	u := strings.ToUpper(base)
	switch u {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(u) == 4 && (strings.HasPrefix(u, "COM") || strings.HasPrefix(u, "LPT")) {
		return u[3] >= '1' && u[3] <= '9'
	}
	return false
}

// isShortName: Windows 8.3 短名形态，如 PROGRA~1、DOCUME~1.TXT、foo~（"~" 或 "~<数字>" 结尾）。
func isShortName(seg string) bool {
	base := seg
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	i := strings.LastIndexByte(base, '~')
	if i < 0 {
		return false
	}
	rest := base[i+1:]
	if rest == "" {
		return true
	}
	for j := 0; j < len(rest); j++ {
		if rest[j] < '0' || rest[j] > '9' {
			return false
		}
	}
	return true
}

func safeDest(outDir, entryPath string) (string, error) {
	if strings.TrimSpace(outDir) == "" {
		return "", core.E(core.ErrBadRequest, "library: empty outDir")
	}
	if err := validEntryPath(entryPath); err != nil {
		return "", err
	}
	dst := filepath.Join(outDir, filepath.FromSlash(entryPath))
	rel, err := filepath.Rel(outDir, dst)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", core.E(core.ErrBadRequest, "library: destination escapes outDir")
	}
	if fi, err := os.Lstat(dst); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", core.E(core.ErrBadRequest, "library: destination is a symlink")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", core.E(core.ErrInternal, "library: stat destination: %v", err)
	}
	// 逐段检查 outDir 下已存在的父目录：任何一段是 symlink 都拒（防目录链接把落盘点带出 outDir）。
	cur := filepath.Clean(outDir)
	segs := strings.Split(entryPath, "/")
	for _, seg := range segs[:len(segs)-1] {
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			return "", core.E(core.ErrInternal, "library: stat parent: %v", err)
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return "", core.E(core.ErrBadRequest, "library: symlink in destination path")
		}
	}
	return dst, nil
}
