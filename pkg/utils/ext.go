package utils

import (
	"path/filepath"
	"strings"
)

// hasExtFold reports whether path ends with ext, ignoring case, so a
// lib.JAR / Foo.KT on a case-insensitive filesystem (Windows, default
// macOS) is recognised instead of silently skipped.
func hasExtFold(path, ext string) bool {
	return strings.EqualFold(filepath.Ext(path), ext)
}
