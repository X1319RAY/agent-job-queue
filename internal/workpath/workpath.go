// Package workpath compares absolute paths as text, for the server, which
// cannot see the workers' disks. Paths may be Windows or POSIX style.
package workpath

import (
	"path"
	"strings"
)

// Within reports whether workdir lies inside one of roots, comparing
// path text only. The server cannot see the worker's disk, so it does not
// resolve symlinks; the worker checks again before running.
//
// Windows paths (a drive letter or a leading backslash) are compared without
// regard to case or separator; POSIX paths are compared exactly. A path of one
// style never lies inside a root of the other.
func Within(workdir string, roots []string) bool {
	wd, ok := normPath(workdir)
	if !ok {
		return false
	}
	for _, r := range roots {
		root, ok := normPath(r)
		if !ok || root.windows != wd.windows {
			continue
		}
		if wd.p == root.p || root.p == "/" || strings.HasPrefix(wd.p, strings.TrimSuffix(root.p, "/")+"/") {
			return true
		}
	}
	return false
}

type normalPath struct {
	p       string
	windows bool
}

func normPath(p string) (normalPath, bool) {
	switch {
	case len(p) >= 3 && isLetter(p[0]) && p[1] == ':' && (p[2] == '\\' || p[2] == '/'):
	case strings.HasPrefix(p, `\\`):
	case strings.HasPrefix(p, "/"):
		return normalPath{p: path.Clean(p)}, true
	default:
		return normalPath{}, false
	}
	s := strings.ToLower(strings.ReplaceAll(p, `\`, "/"))
	if strings.HasPrefix(s, "//") { // UNC: keep the leading double slash
		return normalPath{p: "/" + path.Clean(s[1:]), windows: true}, true
	}
	return normalPath{p: path.Clean(s), windows: true}, true
}

func isLetter(b byte) bool { return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') }

// IsAbs reports whether p is an absolute Windows path (C:\..., \\server\share)
// or an absolute POSIX path (/...).
func IsAbs(p string) bool {
	_, ok := normPath(p)
	return ok
}
