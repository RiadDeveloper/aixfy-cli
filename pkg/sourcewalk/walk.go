// Package sourcewalk is the single shared walk over an extension
// project's sources (src/), used by both the build's source listing
// (listSourceFiles in pkg/commands) and the pre-compile analyzer
// (AnalyzeSources in pkg/analyzer). The two used to walk src/ with
// separate code and drifted apart twice — the analyzer's plain
// WalkDir never descended into symlinked directories (A8R10-01 /
// E8R10-07: a duplicate block name in a component reachable only
// through a symlinked dir shipped silently), and each walk kept
// whichever path it visited first for a symlinked file (B8R10-01:
// a link sorting before its target handed javac a filename that
// did not match the public class). One walker means the compiler
// and the analyzer can never disagree again about which files exist
// or which path names them.
package sourcewalk

import (
	"os"
	"path/filepath"
	"strings"
)

// IsSourceFile reports whether path is an extension source file by
// extension (case-insensitive): Java, Kotlin, AIDL or Xtend.
func IsSourceFile(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".java", ".kt", ".aidl", ".xtend":
		return true
	}
	return false
}

// WalkSources walks srcDir and calls fn once per source file, by its
// LOGICAL path (through any symlink above it, under srcDir), in
// first-seen (lexical walk) order.
//
// Symlinked directories are resolved and walked once per resolved
// target (A-P2-7, A8R7-01): a symlink cycle, or two symlinks to the
// same dir, neither hangs the walk nor yields the same files twice.
// That covers both symlinked-dir shapes — a link under src/
// pointing at a real dir outside src/, and a symlinked src/
// subdir — because the walk follows the link either way.
//
// Files are reported by their logical path, not the resolved target
// path (R2-B3): a .xtend file under src/com/example/link/ comes back
// as src/.../link/Foo.xtend, so filepath.Rel(SrcDir, f) stays inside
// src/ and the generated Java lands in the gen dir. Every consumer
// (javac, kotlinc, the compilers) follows the symlink, so the
// logical path compiles exactly the same file.
//
// Dedup is by resolved path (A9R9-01): a symlinked file whose target
// is also walked is yielded once. When the same underlying file is
// reachable through several paths, the REAL (non-symlink) path wins
// over a symlink path (B8R10-01) — whichever order the walk visits
// them in — so the filename matches the public type the file
// declares and javac / the Xtend compiler accept it. A symlink to a
// file outside src/ is yielded once, by design. A broken symlink
// keeps its logical path, so the compiler still fails loudly on it
// instead of the file being silently dropped.
//
// A dangling symlinked directory is skipped (its target cannot be
// stat'ed, so it never reaches the resolve-and-recurse branch, and
// a dir link carries no source extension to collect) — as
// listSourceFiles always did. A missing srcDir fails the same way
// WalkDir reports it. Callers that must tolerate a missing src/
// ignore the returned error, as before.
func WalkSources(srcDir string, fn func(logicalPath string) error) error {
	seenDirs := make(map[string]bool)
	// resolved path -> index of the kept logical path in collected.
	seenFiles := make(map[string]int)
	// resolved path -> whether the kept path is itself a symlink.
	keptIsLink := make(map[string]bool)
	var collected []string

	var walkSrc func(root, logicalRoot string) error
	walkSrc = func(root, logicalRoot string) error {
		return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			// Logical path of this entry: the path as seen from
			// the project, through any symlink above it.
			logicalPath := path
			if rel, relErr := filepath.Rel(root, path); relErr == nil {
				logicalPath = filepath.Join(logicalRoot, rel)
			}
			isLink := d.Type()&os.ModeSymlink != 0
			if isLink {
				if st, statErr := os.Stat(path); statErr == nil && st.IsDir() {
					target, evalErr := filepath.EvalSymlinks(path)
					if evalErr != nil {
						return evalErr
					}
					if seenDirs[target] {
						return nil
					}
					seenDirs[target] = true
					return walkSrc(target, logicalPath)
				}
			}
			if d.IsDir() {
				if resolved, evalErr := filepath.EvalSymlinks(path); evalErr == nil {
					// A8R7-01: the real dir may already have been
					// walked through a symlink that sorts before
					// it (or through a second symlink / a cycle),
					// so check seenDirs before descending —
					// otherwise its files are collected twice
					// under two logical paths and Kotlin fails
					// with a misleading "Redeclaration". The
					// walk root itself is exempt: the symlink
					// branch marks the target seen before
					// recursing into it, so the root of a
					// symlinked walk is always "seen" by
					// construction and must still be descended.
					if seenDirs[resolved] && path != root {
						return filepath.SkipDir
					}
					seenDirs[resolved] = true
				}
				return nil
			}
			if !IsSourceFile(logicalPath) {
				return nil
			}
			// A9R9-01: dedup by resolved path. A symlink to a file
			// resolves to the same file the walk also reaches
			// directly (or through a second symlink); without this
			// the same file is collected twice under two logical
			// paths. A symlink to a file outside src/ is unaffected
			// — it is only ever reached once, by design. A broken
			// symlink keeps its logical path so the compiler still
			// fails loudly on it instead of silently dropping it.
			resolved := path
			if canon, evalErr := filepath.EvalSymlinks(path); evalErr == nil {
				resolved = canon
			}
			if idx, ok := seenFiles[resolved]; ok {
				// B8R10-01: prefer the real file over the symlink.
				// WalkDir visits in lexical order, so a link whose
				// name sorts before its target's (Linked.java ->
				// SymLink.java) is visited first and would
				// otherwise be the kept path — and javac rejects
				// it ("class SymLink is public, should be declared
				// in a file named SymLink.java"; the Xtend compiler
				// likewise produces no Java for the mismatched
				// file). When the real file turns up later, it
				// replaces the link at the same position.
				if keptIsLink[resolved] && !isLink {
					collected[idx] = logicalPath
					keptIsLink[resolved] = false
				}
				return nil
			}
			seenFiles[resolved] = len(collected)
			keptIsLink[resolved] = isLink
			collected = append(collected, logicalPath)
			return nil
		})
	}
	if err := walkSrc(srcDir, srcDir); err != nil {
		return err
	}
	for _, p := range collected {
		if err := fn(p); err != nil {
			return err
		}
	}
	return nil
}
