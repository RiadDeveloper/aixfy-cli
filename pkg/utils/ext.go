package utils

import (
	"aixfy/pkg/paths"
)

// hasExtFold reports whether path ends with ext, ignoring case, so a
// lib.JAR / Foo.KT on a case-insensitive filesystem (Windows, default
// macOS) is recognised instead of silently skipped. Single shared
// implementation: paths.HasExtFold (pkg/services re-exports it too).
// The two old copies differed only for inputs no call site passes —
// a dotless ext ("jar") or a multi-dot ext (".tar.gz") — where the
// filepath.Ext version said false and the suffix version says true;
// every call site passes a single-dot ext with its leading dot
// (".jar", ".aar", ".kt", ".java"), where both agreed.
func hasExtFold(path, ext string) bool {
	return paths.HasExtFold(path, ext)
}
