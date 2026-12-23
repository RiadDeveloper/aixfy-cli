package utils

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Known ProGuard option typos found in real Fast/Rush projects.
// The canonical case (phone 2026-12-23, LabelView migrated from
// Fast): the project's own src/proguard-rules.pro — which Fast
// itself ships in its template — contains
// "-dontskipnonpubliclibraryclassmember" (missing the final s).
// Fast's shrinker apparently tolerated it; Aixfy's validator
// stopped the migrated project's first build in Prepare. A
// migrated project must build: these unambiguous typos are
// corrected automatically, with a note, both at migration time
// (the file is rewritten) and at build time (the gathered rules
// are corrected in memory, the author's file untouched).
var ProguardOptionTypos = map[string]string{
	"dontskipnonpubliclibraryclassmember": "dontskipnonpubliclibraryclassmembers",
	"skipnonpubliclibraryclassmember":     "skipnonpubliclibraryclassmembers",
	"dontskipnonpubliclibraryclass":       "dontskipnonpubliclibraryclasses",
	"skipnonpubliclibraryclass":           "skipnonpubliclibraryclasses",
	"keepclassmember":                     "keepclassmembers",
	"keepclasseswithmember":               "keepclasseswithmembers",
	"keepclassmembername":                 "keepclassmembernames",
	"keepclasseswithmembername":           "keepclasseswithmembernames",
	"keeppackagename":                     "keeppackagenames",
	"keepattribute":                       "keepattributes",
	"dontwarns":                           "dontwarn",
	"dontnotes":                           "dontnote",
	"repackageclasse":                     "repackageclasses",
	"optimizationpass":                    "optimizationpasses",
}

// FixProguardRuleTypos corrects known option typos at the start
// of directive lines and returns the corrected text plus one
// human note per correction ("line 13: -x corrected to -y").
// Only the directive token is touched; comments, patterns and
// member blocks are left exactly as written.
func FixProguardRuleTypos(content string) (string, []string) {
	lines := strings.Split(content, "\n")
	var notes []string
	for i, raw := range lines {
		trimmed := strings.TrimLeft(raw, " \t")
		if !strings.HasPrefix(trimmed, "-") {
			continue
		}
		rest := trimmed[1:]
		end := strings.IndexAny(rest, " \t,")
		token := rest
		if end >= 0 {
			token = rest[:end]
		}
		fixed, ok := ProguardOptionTypos[token]
		if !ok {
			continue
		}
		indent := raw[:len(raw)-len(trimmed)]
		lines[i] = indent + "-" + fixed + rest[len(token):]
		notes = append(notes, fmt.Sprintf("line %d: -%s corrected to -%s", i+1, token, fixed))
	}
	if len(notes) == 0 {
		return content, nil
	}
	return strings.Join(lines, "\n"), notes
}

// FixupMigratedProguardRules rewrites the migrated project's
// src/proguard-rules.pro with known typos corrected, printing a
// note per correction. A missing file is normal.
func FixupMigratedProguardRules(destProjectDir string) error {
	path := filepath.Join(destProjectDir, "src", "proguard-rules.pro")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to read migrated proguard rules %s: %v", path, err)
	}
	fixed, notes := FixProguardRuleTypos(string(data))
	if len(notes) == 0 {
		return nil
	}
	if err := os.WriteFile(path, []byte(fixed), 0644); err != nil {
		return fmt.Errorf("failed to fix migrated proguard rules %s: %v", path, err)
	}
	for _, n := range notes {
		fmt.Fprintf(os.Stderr, "note: src/proguard-rules.pro %s (known Fast template typo, fixed during migration)\n", n)
	}
	return nil
}
