package utils

import (
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

// outOfPlaceDest picks the destination directory for an
// out-of-place migration (FV2-01). The destination is named
// after the project, so when the user runs the migration from
// the source's parent directory — the natural invocation — the
// plain name points at the source directory itself, which
// always exists and is never empty, and the migration fails
// with "destination directory ... already exists and is not
// empty" before doing anything. In that case the destination
// gets an "-aixfy" suffix instead; the usual non-empty
// destination check still applies to the suffixed path.
func outOfPlaceDest(cwd, name, sourceDir string) string {
	dest := filepath.Join(cwd, name)
	if sameAbsPath(dest, sourceDir) {
		dest = filepath.Join(cwd, name+"-aixfy")
	}
	return dest
}

// sameAbsPath reports whether two paths name the same
// directory, comparing absolute, cleaned spellings so a
// relative source path and an absolute destination built from
// the working directory still match.
func sameAbsPath(a, b string) bool {
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return absA == absB
}

// CopyFile copies a file from src to dst.
//
// Only regular files are copied: src is stat'ed first and a FIFO,
// socket, device or anything else that is not a regular file is
// refused outright — opening one for reading would block forever (a
// FIFO with no writer) or fail with a cryptic error. The copy is
// atomic (temp file in the destination directory, renamed into
// place) and preserves the source permission bits, so an executable
// stays executable.
func CopyFile(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing to copy %s: not a regular file (mode %s)", src, info.Mode())
	}

	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	// Ensure the parent directory exists
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}

	// Write to a temp file in the destination directory and rename
	// it into place, so a failed copy never leaves a truncated dst
	// behind (same pattern as commands.copyFile).
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".aixfy-copy-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := io.Copy(tmp, in); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, dst)
}

// CopyDir copies a directory recursively.
//
// Every entry is lstat'ed, never followed blindly: a FIFO, socket or
// device is refused with a clear error instead of being opened (an
// open-for-read on a FIFO with no writer blocks forever — `aixfy
// migrate` used to hang indefinitely on one), a symlink is recreated
// as a symlink, and only regular files are copied. A symlink whose
// target is absolute or escapes the copied tree is refused: following
// it would copy files from outside the project (or write them
// outside the destination) during a migration.
func CopyDir(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}
	absRoot, err := filepath.Abs(src)
	if err != nil {
		return err
	}
	return copyDir(filepath.Clean(absRoot), srcInfo, src, dst)
}

func copyDir(root string, srcInfo os.FileInfo, src, dst string) error {
	if err := os.MkdirAll(dst, srcInfo.Mode()); err != nil {
		return err
	}

	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())

		info, err := os.Lstat(srcPath)
		if err != nil {
			return err
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			if err := copySymlink(root, srcPath, dstPath); err != nil {
				return err
			}
		case info.IsDir():
			// Skip self-referential or backup directories to avoid infinite loop
			if entry.Name() == "Rush-LegacySource" || entry.Name() == "Fast-LegacySource" || entry.Name() == "LegacySource" || entry.Name() == "RushBackup" || entry.Name() == "FastBackup" || entry.Name() == "LegacyBackup" || entry.Name() == ".git" {
				continue
			}
			subInfo, err := os.Stat(srcPath)
			if err != nil {
				return err
			}
			if err := copyDir(root, subInfo, srcPath, dstPath); err != nil {
				return err
			}
		case info.Mode().IsRegular():
			if err := CopyFile(srcPath, dstPath); err != nil {
				return err
			}
		default:
			return fmt.Errorf("refusing to copy %s: not a regular file, directory or symlink (mode %s)", srcPath, describeMode(info.Mode()))
		}
	}
	return nil
}

// describeMode names the non-regular file type for an error message
// (named pipe, socket, device, ...).
func describeMode(m os.FileMode) string {
	switch {
	case m&os.ModeNamedPipe != 0:
		return "named pipe (FIFO)"
	case m&os.ModeSocket != 0:
		return "socket"
	case m&os.ModeCharDevice != 0:
		return "character device"
	case m&os.ModeDevice != 0:
		return "device"
	default:
		return m.String()
	}
}

// copySymlink recreates the symlink at srcPath as a symlink at
// dstPath with the same target text. Absolute targets and targets
// that resolve outside the copied tree (root) are refused: a
// migration must never pull files in from outside the project.
func copySymlink(root, srcPath, dstPath string) error {
	target, err := os.Readlink(srcPath)
	if err != nil {
		return err
	}
	if filepath.IsAbs(target) {
		return fmt.Errorf("refusing to copy symlink %s: absolute target %q", srcPath, target)
	}
	resolved := filepath.Join(filepath.Dir(srcPath), target)
	abs, err := filepath.Abs(resolved)
	if err != nil {
		return fmt.Errorf("refusing to copy symlink %s: cannot resolve target %q: %v", srcPath, target, err)
	}
	if abs != root && !strings.HasPrefix(abs, root+string(filepath.Separator)) {
		return fmt.Errorf("refusing to copy symlink %s: target %q escapes the copied tree", srcPath, target)
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0755); err != nil {
		return err
	}
	// A previous run may have left a file at dstPath; remove it so
	// the symlink lands instead of failing with EEXIST.
	if _, err := os.Lstat(dstPath); err == nil {
		if err := os.Remove(dstPath); err != nil {
			return err
		}
	}
	return os.Symlink(target, dstPath)
}

// collectLocalDeps lists the .jar/.aar files under depsDir, relative
// to it (forward slashes), de-duplicated exactly. A walk
// error (an unreadable entry, a missing directory) is an error: the
// old inline walks in MigrateFast/MigrateRush swallowed it and the
// dep silently never reached the migrated project.
func collectLocalDeps(depsDir string) ([]string, error) {
	var deps []string
	seen := make(map[string]bool)
	err := filepath.WalkDir(depsDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if hasExtFold(d.Name(), ".jar") || hasExtFold(d.Name(), ".aar") {
			rel, err := filepath.Rel(depsDir, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			// Exact dedup only: A.jar and a.jar are two different
			// files on a case-sensitive filesystem, and dropping
			// one silently lost a declared library.
			if !seen[rel] {
				seen[rel] = true
				deps = append(deps, rel)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list local dependencies in %s: %v", depsDir, err)
	}
	return deps, nil
}

// stripJavaComments blanks out // line comments and /* */ block
// comments in Java/Kotlin source, keeping newlines (so line numbers
// and the line count are unchanged) and leaving string/char literals
// untouched — a URL in a string ("https://…") is not a comment.
// Used when testing whether source really contains an import or
// annotation: a mention inside a comment must not count.
//
// The scanner is a small stack machine, because strings nest:
//   - `"""..."""` text blocks (Java) / raw strings (Kotlin) are one
//     literal: `//`, `/*` and `"` inside them are content, and only
//     the closing `"""` ends them. (A `\"""` sequence is the one
//     case the two languages disagree on — an escape in a Java text
//     block, a literal backslash + terminator in a Kotlin raw
//     string — so no escape handling is done inside raw strings.)
//   - Kotlin `${...}` templates inside a `"..."` string hold real
//     code: a nested string in there (e.g. "${s.replace("/", "//")}")
//     must not flip the scanner out of the outer string, and a `}`
//     closes the template. Templates nest, and so do the strings
//     and raw strings inside them.
func stripJavaComments(src string) string {
	out := []byte(src)
	const (
		stCode = iota
		stLineComment
		stBlockComment
		stStr
		stCharLit
		stRawStr
		stTemplate
	)
	type frame struct {
		state  int
		braces int // stTemplate only: nested { depth inside ${...}
	}
	stack := []frame{{state: stCode}}
	top := func() *frame { return &stack[len(stack)-1] }

	// blank reports whether the byte at i is a comment opener and,
	// when it is, blanks the opener and pushes the comment state.
	pushComment := func(i int) bool {
		if i+1 < len(out) && out[i+1] == '/' {
			out[i], out[i+1] = ' ', ' '
			stack = append(stack, frame{state: stLineComment})
			return true
		}
		if i+1 < len(out) && out[i+1] == '*' {
			out[i], out[i+1] = ' ', ' '
			stack = append(stack, frame{state: stBlockComment})
			return true
		}
		return false
	}
	// pushString reports whether the bytes at i open a string and,
	// when they do, pushes its state: `"""` opens a raw string.
	pushString := func(i int) bool {
		if i+2 < len(out) && out[i+1] == '"' && out[i+2] == '"' {
			stack = append(stack, frame{state: stRawStr})
			return true
		}
		stack = append(stack, frame{state: stStr})
		return true
	}

	for i := 0; i < len(out); i++ {
		c := out[i]
		switch top().state {
		case stCode, stTemplate:
			if top().state == stTemplate {
				switch c {
				case '{':
					top().braces++
					continue
				case '}':
					if top().braces == 0 {
						stack = stack[:len(stack)-1]
					} else {
						top().braces--
					}
					continue
				}
			}
			switch {
			case c == '/':
				if pushComment(i) {
					i++
				}
			case c == '"':
				pushString(i)
				if top().state == stRawStr {
					i += 2
				}
			case c == '\'':
				stack = append(stack, frame{state: stCharLit})
			case c == '$' && top().state == stTemplate && i+1 < len(out) && out[i+1] == '{':
				// A nested template inside a template expression.
				stack = append(stack, frame{state: stTemplate})
				i++
			}
		case stLineComment:
			if c == '\n' {
				stack = stack[:len(stack)-1]
			} else {
				out[i] = ' '
			}
		case stBlockComment:
			if c == '*' && i+1 < len(out) && out[i+1] == '/' {
				out[i], out[i+1] = ' ', ' '
				i++
				stack = stack[:len(stack)-1]
			} else if c != '\n' {
				out[i] = ' '
			}
		case stStr:
			if c == '\\' && i+1 < len(out) {
				i++
			} else if c == '"' {
				stack = stack[:len(stack)-1]
			} else if c == '$' && i+1 < len(out) && out[i+1] == '{' {
				stack = append(stack, frame{state: stTemplate})
				i++
			}
		case stCharLit:
			if c == '\\' && i+1 < len(out) {
				i++
			} else if c == '\'' {
				stack = stack[:len(stack)-1]
			}
		case stRawStr:
			// Everything is content until the closing delimiter;
			// no escapes, no comments, no templates in here.
			if c == '"' && i+2 < len(out) && out[i+1] == '"' && out[i+2] == '"' {
				i += 2
				stack = stack[:len(stack)-1]
			}
		}
	}
	return string(out)
}

// stripJavaLiterals blanks the contents of string, char and
// raw-string literals in Java/Kotlin source, replacing every
// character except newlines with a space — so a regex looking for
// a real declaration (a class name, an import, an annotation)
// never matches text that only occurs inside a literal. Line
// numbers and the line count are unchanged, so the blanked text
// can be searched line-by-line in parallel with the original.
//
// Run it AFTER stripJavaComments: comments are already blank, so
// a quote inside a comment cannot open a phantom literal, and a
// comment marker inside a string was never a comment. The scanner
// itself needs no comment states. Kotlin ${...} templates hold
// real code, but it is still inside a string literal — a `class`
// there is not a declaration — so the whole string, templates
// included, is blanked. Raw strings (`"""..."""`, Java text blocks
// and Kotlin raw strings) are one literal: only the closing `"""`
// ends them, and no escape handling is done inside, matching
// stripJavaComments.
func stripJavaLiterals(src string) string {
	out := []byte(src)
	const (
		litCode = iota
		litStr
		litChar
		litRawStr
	)
	state := litCode
	blank := func(i int) {
		if out[i] != '\n' {
			out[i] = ' '
		}
	}
	for i := 0; i < len(out); i++ {
		c := out[i]
		switch state {
		case litCode:
			switch {
			case c == '"' && i+2 < len(out) && out[i+1] == '"' && out[i+2] == '"':
				blank(i)
				blank(i + 1)
				blank(i + 2)
				i += 2
				state = litRawStr
			case c == '"':
				blank(i)
				state = litStr
			case c == '\'':
				blank(i)
				state = litChar
			}
		case litStr:
			if c == '\\' && i+1 < len(out) {
				blank(i)
				blank(i + 1)
				i++
			} else if c == '"' {
				blank(i)
				state = litCode
			} else {
				blank(i)
			}
		case litChar:
			if c == '\\' && i+1 < len(out) {
				blank(i)
				blank(i + 1)
				i++
			} else if c == '\'' {
				blank(i)
				state = litCode
			} else {
				blank(i)
			}
		case litRawStr:
			if c == '"' && i+2 < len(out) && out[i+1] == '"' && out[i+2] == '"' {
				blank(i)
				blank(i + 1)
				blank(i + 2)
				i += 2
				state = litCode
			} else {
				blank(i)
			}
		}
	}
	return string(out)
}

// Helper to check if string contains case-insensitive substring
func ContainsIgnoreCase(s, substr string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(substr))
}

// toParamCase formats a name into parameter case (hyphenated lowercase)
func ToParamCase(s string) string {
	var words []string
	var current strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		// Characters illegal in a file name on Windows
		// (<>:"/\|?* and control characters) break words like a
		// space does: the param-case name is also the .iml file
		// name, so a project called `My<Ext>&"Test` could never
		// scaffold on Windows. `&` stays — it is legal in a file
		// name and is XML-escaped where it is interpolated.
		if c == '<' || c == '>' || c == ':' || c == '"' || c == '/' || c == '\\' || c == '|' || c == '?' || c == '*' || c < 0x20 {
			if current.Len() > 0 {
				words = append(words, current.String())
				current.Reset()
			}
			continue
		}
		if c == '-' || c == '_' || c == ' ' {
			if current.Len() > 0 {
				words = append(words, current.String())
				current.Reset()
			}
			continue
		}
		if i > 0 && c >= 'A' && c <= 'Z' && !(s[i-1] >= 'A' && s[i-1] <= 'Z') {
			if current.Len() > 0 {
				words = append(words, current.String())
				current.Reset()
			}
		}
		current.WriteByte(c)
	}
	if current.Len() > 0 {
		words = append(words, current.String())
	}
	for i := range words {
		words[i] = strings.ToLower(words[i])
	}
	return strings.Join(words, "-")
}

// TitleCase uppercases the first letter of s (replaces the deprecated
// strings.Title, which also mishandles non-ASCII input).
func TitleCase(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// relativizeForProject returns path as a project-relative
// forward-slash path when it lives inside projectDir, absolute
// otherwise — the same rule the editor files in pkg/commands use.
func relativizeForProject(projectDir, path string) string {
	abs := path
	if a, err := filepath.Abs(path); err == nil {
		abs = a
	}
	projAbs := projectDir
	if a, err := filepath.Abs(projectDir); err == nil {
		projAbs = a
	}
	if rel, err := filepath.Rel(projAbs, abs); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(abs)
}

// xmlEscape escapes a value for an XML text node or attribute value
// (<, >, &, ' and " all become entities). Use it for every name or
// path interpolated into a generated XML file: a project name or a
// jar path with `&` or `<` in it otherwise produces malformed XML
// that IntelliJ/Eclipse cannot read (D-P2-23).
func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// yamlQuote renders one scalar as YAML, quoting it when it contains
// characters that would break a plain scalar (`:`, `#`, quotes...).
func yamlQuote(v string) string {
	if strings.Contains(v, "\n") {
		// A block scalar here would break the list item / key it
		// is interpolated into; a double-quoted scalar stays on
		// one line and reads back byte-for-byte.
		n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v, Style: yaml.DoubleQuotedStyle}
		if b, err := yaml.Marshal(n); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	b, err := yaml.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%q", v)
	}
	return strings.TrimSpace(string(b))
}

// backupIfExists copies an existing file to <path>.pre-aixfy.bak before
// it is overwritten, so an in-place migration never silently destroys
// a hand-written README.md, .gitignore or editor file. No-op when the
// file does not exist yet (fresh destination), or when a backup already
// exists (the first backup is kept). A failed read or write is an
// error: the old code ignored both and the caller overwrote the
// original anyway, so the file the backup was meant to protect was
// lost with no backup at all.
func backupIfExists(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	bak := path + ".pre-aixfy.bak"
	if bakInfo, err := os.Stat(bak); err == nil {
		if !bakInfo.Mode().IsRegular() {
			return fmt.Errorf("backup path %s already exists and is not a regular file — cannot back up %s", bak, path)
		}
		return nil // keep the first backup; do not overwrite it
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to back up %s before overwriting it: %v", path, err)
	}
	if err := os.WriteFile(bak, data, info.Mode().Perm()); err != nil {
		return fmt.Errorf("failed to write backup %s: %v", bak, err)
	}
	return nil
}

// writeScaffoldFile backs up an existing file, then writes content.
func writeScaffoldFile(path string, content []byte) error {
	if err := backupIfExists(path); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return os.WriteFile(path, content, 0644)
}

// checkBackupDirFree refuses a backup dir that already exists
// non-empty: a stale backup from an earlier failed run must never
// be merged with a fresh one — the merge could mix two runs' files,
// and a later rollback could restore stale ones. An empty dir (or
// no dir at all) is fine. Same guard backupTemplateInPlace has
// always had; Rush/Fast did not check, and a stale Rush-LegacySource
// was silently merged (D-P2-25/D-P2-36).
func checkBackupDirFree(backupDir string) error {
	if fi, err := os.Stat(backupDir); err == nil {
		if !fi.IsDir() {
			return fmt.Errorf("backup path %s already exists as a file — remove it or migrate out of place", backupDir)
		}
		if subs, err := os.ReadDir(backupDir); err == nil && len(subs) > 0 {
			return fmt.Errorf("backup directory %s already exists and is not empty — remove it or migrate out of place", backupDir)
		}
	}
	return nil
}

// copyBackupSubDirs copies each existing subdirectory of projectDir
// into backupDir, in order, WITHOUT removing any original yet. A
// failure leaves every original in place — the caller removes the
// partial backup and reports that nothing was moved. Missing dirs
// and non-directory entries are skipped, like the old inline loops.
// The originals are removed only after every copy succeeded (and
// only under the armed rollback — see MigrateRush/MigrateFast), so
// a backup can never again fail midway into a half-moved project
// (D-P2-25/D-P2-36).
func copyBackupSubDirs(projectDir, backupDir string, subDirs []string) error {
	for _, d := range subDirs {
		p := filepath.Join(projectDir, d)
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			if err := CopyDir(p, filepath.Join(backupDir, d)); err != nil {
				return fmt.Errorf("failed to backup directory %s: %v", d, err)
			}
		}
	}
	return nil
}

// migrateBackupSubDirs are the project subdirectories an in-place
// migration moves into the legacy-source backup (and re-creates from
// it): exactly these are partial dest outputs on a late failure.
var migrateBackupSubDirs = []string{"src", "assets", "deps", "out"}

// migrateScaffoldRootFiles are the project-root files ScaffoldConfigs
// writes, each through writeScaffoldFile (which leaves a
// "<path>.pre-aixfy.bak" copy when the file pre-existed).
var migrateScaffoldRootFiles = []string{".gitignore", "README.md", "aixfy.yml", ".project", ".classpath"}

// snapshotScaffoldTargets records which scaffold-target paths exist
// in projectDir at rollback-arm time, so the rollback can tell a file
// the scaffold created (remove it) from a pre-existing file the
// scaffold never touched (leave it alone). A pre-existing file the
// scaffold did overwrite is recognised by its .pre-aixfy.bak copy
// instead — see restoreScaffoldedFile.
func snapshotScaffoldTargets(projectDir string) map[string]bool {
	existing := map[string]bool{}
	for _, f := range migrateScaffoldRootFiles {
		if _, err := os.Stat(filepath.Join(projectDir, f)); err == nil {
			existing[f] = true
		}
	}
	// The .idea tree, if any: every file in it predates the scaffold.
	_ = filepath.WalkDir(filepath.Join(projectDir, ".idea"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(projectDir, path)
		if err != nil {
			return nil
		}
		existing[rel] = true
		return nil
	})
	return existing
}

// rollbackInPlaceMigration undoes an in-place migration whose backup
// phase already succeeded and whose later step failed: it removes the
// partial destination outputs, copies the backup contents back
// (src/assets/deps/out + the rush.yml/fast.yml), and removes the
// backup dir. A file the scaffold overwrote is restored from its
// .pre-aixfy.bak copy; a file the scaffold created fresh is removed;
// a pre-existing file the scaffold never touched (recorded in
// preexisting, taken at arm time) is left alone. On any restore
// failure it returns an error and leaves the backup dir in place so
// the author can restore by hand.
func rollbackInPlaceMigration(projectDir, backupDir, ymlName string, preexisting map[string]bool) error {
	// 1. Remove the partial dest outputs.
	for _, d := range migrateBackupSubDirs {
		if err := os.RemoveAll(filepath.Join(projectDir, d)); err != nil {
			return fmt.Errorf("rollback: failed to remove partial %s: %v", d, err)
		}
	}
	for _, f := range migrateScaffoldRootFiles {
		if err := restoreScaffoldedFile(filepath.Join(projectDir, f), preexisting[f]); err != nil {
			return err
		}
	}
	if err := rollbackIdeaDir(filepath.Join(projectDir, ".idea"), preexisting); err != nil {
		return err
	}
	// 2. Copy the backup contents back.
	for _, d := range migrateBackupSubDirs {
		src := filepath.Join(backupDir, d)
		if fi, err := os.Stat(src); err == nil && fi.IsDir() {
			if err := CopyDir(src, filepath.Join(projectDir, d)); err != nil {
				return fmt.Errorf("rollback: failed to restore %s from backup: %v", d, err)
			}
		}
	}
	if err := CopyFile(filepath.Join(backupDir, ymlName), filepath.Join(projectDir, ymlName)); err != nil {
		return fmt.Errorf("rollback: failed to restore %s from backup: %v", ymlName, err)
	}
	// 3. Remove the backup dir.
	if err := os.RemoveAll(backupDir); err != nil {
		return fmt.Errorf("rollback: failed to remove backup dir %s: %v", backupDir, err)
	}
	return nil
}

// restoreScaffoldedFile removes a file ScaffoldConfigs wrote, or
// restores the pre-existing file it overwrote (writeScaffoldFile
// leaves a "<path>.pre-aixfy.bak" copy). A file that pre-existed at
// arm time and carries no .bak was never touched by the scaffold and
// is left alone; a missing file is a no-op.
func restoreScaffoldedFile(path string, preexisting bool) error {
	bak := path + ".pre-aixfy.bak"
	if _, err := os.Stat(bak); err == nil {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("rollback: failed to remove scaffolded %s: %v", path, err)
		}
		if err := os.Rename(bak, path); err != nil {
			return fmt.Errorf("rollback: failed to restore %s from backup: %v", path, err)
		}
		return nil
	}
	if preexisting {
		return nil
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("rollback: failed to remove scaffolded %s: %v", path, err)
	}
	return nil
}

// rollbackIdeaDir removes the IntelliJ files ScaffoldConfigs wrote
// under .idea (restoring any it overwrote from their .pre-aixfy.bak
// copies) and prunes the directories left empty. Files the scaffold
// never wrote — e.g. a pre-existing workspace.xml — are left alone.
func rollbackIdeaDir(ideaDir string, preexisting map[string]bool) error {
	err := filepath.WalkDir(ideaDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() || strings.HasSuffix(path, ".pre-aixfy.bak") {
			return nil
		}
		name := d.Name()
		scaffolded := name == "misc.xml" || name == "modules.xml" ||
			name == "local-deps.xml" || name == "provided-deps.xml" ||
			strings.HasSuffix(name, ".iml")
		if !scaffolded {
			return nil
		}
		rel, rerr := filepath.Rel(filepath.Dir(ideaDir), path)
		if rerr != nil {
			rel = ""
		}
		return restoreScaffoldedFile(path, preexisting[rel])
	})
	if err != nil {
		return fmt.Errorf("rollback: failed to clean .idea: %v", err)
	}
	// Prune directories left empty, deepest first.
	for _, dir := range []string{filepath.Join(ideaDir, "libraries"), ideaDir} {
		if err := removeDirIfEmpty(dir); err != nil {
			return fmt.Errorf("rollback: failed to remove %s: %v", dir, err)
		}
	}
	return nil
}

// removeDirIfEmpty removes dir when it exists and holds no entries;
// a missing or non-empty dir is a no-op.
func removeDirIfEmpty(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(entries) > 0 {
		return nil
	}
	return os.Remove(dir)
}

// ScaffoldConfigs creates standard project files (aixfy.yml, .gitignore, README.md, IntelliJ IDEA & Eclipse configurations)
// ScaffoldExtras carries the build settings a source project
// declared that the base scaffold has no parameter for (Fast's
// R8/gen_docs/shadow_blocks/auto_version/deannonate/
// filter_mit_classes/desugar_dex). Pointer bools: nil means the
// source never declared it, so the scaffold default stands; a
// declared false is carried over as false, never flipped.
// Dropping these silently changed the migrated extension's
// build (phone 2026-12-23: LabelView fast.yml had R8: true,
// deannonate: true, gen_docs/shadow_blocks: true — the migrated
// aixfy.yml lost all of them and flipped deannonate to false).
type ScaffoldExtras struct {
	R8               *bool
	DesugarDex       *bool
	GenDocs          *bool
	ShadowBlocks     *bool
	AutoVersion      *bool
	Deannonate       *bool
	FilterMitClasses *bool
	// Desugar is the desugar: line itself. Nil keeps the legacy
	// scaffold default (true, for the template migration); a
	// Rush/Fast migration passes the declared value explicitly,
	// so desugar_dex: false no longer lands next to a hardcoded
	// desugar: true that contradicts it.
	Desugar *bool
	// LiveLines are Aixfy keys carried over verbatim from the
	// source config (native:, xmls:, shared_deps:, ...).
	LiveLines []string
	// PreservedLines are source settings with no Aixfy
	// equivalent, kept as a comment block so nothing is lost.
	PreservedLines []string
}

func ScaffoldConfigs(projectDir string, name string, authors []string, version string, minSdk int, isKotlin bool, deps []string, providedDeps []string, providedJars []string, providedSources []string, proguard *bool, repositories []string, assets []string, xmls []string, kotlinVersion string, extras ...*ScaffoldExtras) error {
	paramName := ToParamCase(name)

	// 1. .gitignore
	dotGitignore := "/out\n/.AIXFY\n"
	if err := writeScaffoldFile(filepath.Join(projectDir, ".gitignore"), []byte(dotGitignore)); err != nil {
		return err
	}

	// 2. README.md
	readmeMd := fmt.Sprintf("# %s\n\nAn App Inventor 2 extension migrated using AIXFY.\n", name)
	if err := writeScaffoldFile(filepath.Join(projectDir, "README.md"), []byte(readmeMd)); err != nil {
		return err
	}

	// 3. aixfy.yml — every interpolated string is YAML-quoted, so an
	// author like `John: Doe` or a dep containing `#` cannot break
	// the file.
	depHeader := "dependencies:"
	var depLines []string
	if len(deps) > 0 {
		for _, dep := range deps {
			depLines = append(depLines, fmt.Sprintf("- %s", yamlQuote(dep)))
		}
	} else {
		depHeader = "#dependencies:"
		depLines = append(depLines, "#- example.jar")
	}

	provHeader := "provided_dependencies:"
	var provLines []string
	if len(providedDeps) > 0 {
		for _, dep := range providedDeps {
			provLines = append(provLines, fmt.Sprintf("- %s", yamlQuote(dep)))
		}
	} else {
		provHeader = "#provided_dependencies:"
		provLines = append(provLines, "#- com.example:foo-bar:1.2.3")
	}

	var authorLines []string
	for _, a := range authors {
		if strings.TrimSpace(a) == "" {
			continue
		}
		authorLines = append(authorLines, fmt.Sprintf("  - %s", yamlQuote(a)))
	}
	if len(authorLines) == 0 {
		fmt.Fprintln(os.Stderr, "warning: the source project declares no author — aixfy.yml gets the placeholder author \"migrated\"; set authors: to your name")
		authorLines = append(authorLines, "  - migrated")
	}

	ktVer := kotlinVersion
	if ktVer == "" {
		ktVer = DefaultKtVersion
	}
	ktPart := ""
	if isKotlin {
		ktPart = fmt.Sprintf("\nkotlin:\n  compiler_version: %s\n", yamlQuote(ktVer))
		if len(deps) == 0 || (len(deps) == 1 && deps[0] == "#- example.jar") {
			depLines = []string{fmt.Sprintf("- org.jetbrains.kotlin:kotlin-stdlib:%s", ktVer)}
			depHeader = "dependencies:"
		}
	}

	// proguard defaults to FALSE when nil, like `aixfy create`
	// (the old default of true shrank migrated extensions that the
	// author never asked to shrink).
	proguardVal := false
	if proguard != nil {
		proguardVal = *proguard
	}

	var extraLines []string
	if len(repositories) > 0 {
		extraLines = append(extraLines, "repositories:")
		for _, r := range repositories {
			extraLines = append(extraLines, fmt.Sprintf("  - %s", yamlQuote(r)))
		}
	}
	if len(assets) > 0 {
		extraLines = append(extraLines, "assets:")
		for _, a := range assets {
			extraLines = append(extraLines, fmt.Sprintf("  - %s", yamlQuote(a)))
		}
	}
	if len(xmls) > 0 {
		extraLines = append(extraLines, "xmls:")
		for _, x := range xmls {
			extraLines = append(extraLines, fmt.Sprintf("  - %s", yamlQuote(x)))
		}
	}
	if len(extras) > 0 && extras[0] != nil {
		ex := extras[0]
		addBool := func(key string, v *bool) {
			if v != nil {
				extraLines = append(extraLines, fmt.Sprintf("%s: %t", key, *v))
			}
		}
		addBool("R8", ex.R8)
		addBool("desugar_dex", ex.DesugarDex)
		addBool("gen_docs", ex.GenDocs)
		addBool("shadow_blocks", ex.ShadowBlocks)
		addBool("auto_version", ex.AutoVersion)
		addBool("filter_mit_classes", ex.FilterMitClasses)
		extraLines = append(extraLines, ex.LiveLines...)
	}
	extra := ""
	if len(extraLines) > 0 {
		extra = strings.Join(extraLines, "\n") + "\n"
	}
	deannonateVal := false
	desugarVal := true
	var preserved string
	if len(extras) > 0 && extras[0] != nil {
		if extras[0].Deannonate != nil {
			deannonateVal = *extras[0].Deannonate
		}
		if extras[0].Desugar != nil {
			desugarVal = *extras[0].Desugar
		}
		if len(extras[0].PreservedLines) > 0 {
			preserved = strings.Join(extras[0].PreservedLines, "\n") + "\n"
		}
	}

	aixfyYml := fmt.Sprintf(`version: %s
min_sdk: %d
desugar: %t
proguard: %t
deannonate: %t
authors:
%s
%s
%s
%s
%s
%s
%s%s`, yamlQuote(version), minSdk, desugarVal, proguardVal, deannonateVal, strings.Join(authorLines, "\n"), depHeader, strings.Join(depLines, "\n"), provHeader, strings.Join(provLines, "\n"), extra, ktPart, preserved)

	if err := writeScaffoldFile(filepath.Join(projectDir, "aixfy.yml"), []byte(aixfyYml)); err != nil {
		return err
	}

	// 4. IntelliJ IDEA files (A-IMP-4: the level follows the
	// detected JDK major — a migrated project has no java_version
	// configured yet — instead of a hardcoded 8).
	ijLevel := DetectedJDKMajor()
	if ijLevel < 8 {
		ijLevel = 8
	}
	ideaDir := filepath.Join(projectDir, ".idea")
	if err := os.MkdirAll(filepath.Join(ideaDir, "libraries"), 0755); err != nil {
		return err
	}

	ijMiscXml := `<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
    <component name="ProjectRootManager" version="2" languageLevel="` + IntelliJLanguageLevel(ijLevel) + `" project-jdk-name="` + strconv.Itoa(ijLevel) + `" project-jdk-type="JavaSDK">
        <output url="file://$PROJECT_DIR$/classes" />
    </component>
</project>
`
	if err := writeScaffoldFile(filepath.Join(ideaDir, "misc.xml"), []byte(ijMiscXml)); err != nil {
		return err
	}

	ijLocalDepsXml := `<component name="libraryTable">
    <library name="local-deps">
        <CLASSES>
            <root url="file://$PROJECT_DIR$/deps" />
        </CLASSES>
        <JAVADOC />
        <SOURCES />
        <jarDirectory url="file://$PROJECT_DIR$/deps" recursive="false" />
    </library>
</component>
`
	if err := writeScaffoldFile(filepath.Join(ideaDir, "libraries", "local-deps.xml"), []byte(ijLocalDepsXml)); err != nil {
		return err
	}

	var classes []string
	for _, c := range providedJars {
		classes = append(classes, `            <root url="jar://`+xmlEscape(filepath.ToSlash(c))+`!/"/>`)
	}
	var sources []string
	for _, s := range providedSources {
		sources = append(sources, `            <root url="jar://`+xmlEscape(filepath.ToSlash(s))+`!/"/>`)
	}

	ijProvidedDepsXml := fmt.Sprintf(`<component name="libraryTable">
    <library name="provided-deps">
        <CLASSES>
%s
        </CLASSES>
        <SOURCES>
%s
        </SOURCES>
        <JAVADOC />
    </library>
</component>
`, strings.Join(classes, "\n"), strings.Join(sources, "\n"))

	if err := writeScaffoldFile(filepath.Join(ideaDir, "libraries", "provided-deps.xml"), []byte(ijProvidedDepsXml)); err != nil {
		return err
	}

	ijImlXml := `<?xml version="1.0" encoding="UTF-8"?>
<module type="JAVA_MODULE" version="4">
    <component name="NewModuleRootManager" inherit-compiler-output="true">
        <exclude-output />
        <content url="file://$MODULE_DIR$">
            <sourceFolder url="file://$MODULE_DIR$/src" isTestSource="false" />
        </content>
        <orderEntry type="inheritedJdk" />
        <orderEntry type="sourceFolder" forTests="false" />
        <orderEntry type="library" name="provided-deps" level="project" />
        <orderEntry type="library" name="local-deps" level="project" />
    </component>`
	if isKotlin {
		ijImlXml += `
    <component name="FacetManager">
        <facet type="kotlin-language" name="Kotlin">
            <configuration version="5" platform="` + IntelliJJvmPlatform(ijLevel) + `" useProjectSettings="false">
                <compilerSettings />
                <compilerArguments />
            </configuration>
        </facet>
    </component>`
	}
	ijImlXml += `
</module>
`
	if err := writeScaffoldFile(filepath.Join(ideaDir, paramName+".iml"), []byte(ijImlXml)); err != nil {
		return err
	}

	ijModulesXml := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<project version="4">
    <component name="ProjectModuleManager">
        <modules>
            <module fileurl="file://$PROJECT_DIR$/.idea/%s.iml" filepath="$PROJECT_DIR$/.idea/%s.iml" />
        </modules>
    </component>
</project>
`, xmlEscape(paramName), xmlEscape(paramName))
	if err := writeScaffoldFile(filepath.Join(ideaDir, "modules.xml"), []byte(ijModulesXml)); err != nil {
		return err
	}

	// 5. Eclipse files
	dotProject := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<projectDescription>
    <name>%s</name>
    <comment></comment>
    <projects></projects>
    <buildSpec>
        <buildCommand>
            <name>org.eclipse.jdt.core.javabuilder</name>
            <arguments></arguments>
        </buildCommand>
    </buildSpec>
    <natures>
        <nature>org.eclipse.jdt.core.javanature</nature>
    </natures>
</projectDescription>
`, xmlEscape(paramName))
	if err := writeScaffoldFile(filepath.Join(projectDir, ".project"), []byte(dotProject)); err != nil {
		return err
	}

	// .classpath lib entries are project-relative by format (same as
	// create.go's dotClasspath): jars inside the project stay
	// relative, outside ones absolute. Sources jars attach as a
	// sourcepath attribute on their binary entry, never as entries of
	// their own. The binary for a sources jar is found by stripping
	// "-sources" from its file name.
	sourcesByBinary := make(map[string]string)
	for _, s := range providedSources {
		bin := strings.TrimSuffix(s, ".jar")
		bin = strings.TrimSuffix(bin, "-sources") + ".jar"
		sourcesByBinary[filepath.Base(bin)] = s
	}
	var classpathentry []string
	seenClasspath := make(map[string]bool)
	for _, c := range providedJars {
		rel := relativizeForProject(projectDir, c)
		if seenClasspath[rel] {
			continue
		}
		seenClasspath[rel] = true
		if s, ok := sourcesByBinary[filepath.Base(c)]; ok && s != "" {
			classpathentry = append(classpathentry, `    <classpathentry kind="lib" path="`+xmlEscape(rel)+`" sourcepath="`+xmlEscape(relativizeForProject(projectDir, s))+`"/>`)
		} else {
			classpathentry = append(classpathentry, `    <classpathentry kind="lib" path="`+xmlEscape(rel)+`"/>`)
		}
	}
	dotClasspath := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<classpath>
    <classpathentry kind="con" path="org.eclipse.jdt.launching.JRE_CONTAINER"/>
    <classpathentry kind="src" path="src/" />
	<classpathentry kind="output" path=".AIXFY/build/classes"/>
%s
</classpath>
`, strings.Join(classpathentry, "\n"))
	if err := writeScaffoldFile(filepath.Join(projectDir, ".classpath"), []byte(dotClasspath)); err != nil {
		return err
	}

	return nil
}
