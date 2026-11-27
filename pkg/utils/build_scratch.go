package utils

import (
	"strings"
)

// IsBuildScratchFile reports whether a file name (base name, no
// directories) is a scratch/temp file left behind by a build step,
// rather than a real build output.
//
// Several build steps write their output to a temp file in the same
// directory and rename it into place on success — the Java
// relocator (`.<output>.<rand>.tmp` next to the output jar, see
// aixfy-relocator/.../Relocator.kt: `Files.createTempFile(parent,
// "." + output.name + ".", ".tmp")`), Go's atomic writers
// (`.aixfy-copy-*`, `.aixfy-jar-*`, `.aixfy-kotlinmod-*`,
// `.aixfy-unzip-*`, `.aixfy-doctor-*`, `.aixfy-save-*`,
// `.aixfy-stored-*`), `.components-order-*` and `.jetified-*`. A
// normal failure deletes the temp file again, but a kill mid-step
// (SIGKILL, runtime restart, power loss) cannot run any cleanup,
// so the temp file survives into the next build.
//
// Such a file must never be treated as build input or shipped in
// the .aix: the staging dir (`.AIXFY/build/raw/`) is zipped wholesale
// by assemble(), so a stale 9 MB relocator temp once inflated a
// 6 KB .aix past the 4 MB Designer limit — and the fingerprint did
// not cover the staging dir, so the poisoned .aix was then reported
// "up to date" and re-published without rebuilding.
//
// The match is deliberately narrow — only the exact shapes the
// tool itself produces — because the sweep walks the WHOLE staging
// dir, including the staged user assets under `raw/assets/` (the
// old comment on the sweep claiming "assets are never touched"
// was wrong: a user asset called `data.tmp` was deleted by the
// sweep before it could ship). A plain `.tmp` or `.temp` file is a
// REAL file and never matches: no build step writes a bare
// `.tmp`/`.temp` temp, so `foo.tmp`, `data.tmp` and `notes.temp`
// are user assets. The relocator shape is pinned to what
// createTempFile actually emits — a leading dot, a `.relocated.`
// segment (both relocator outputs end in `.relocated` or
// `.relocated.jar`), and a digits-only tail before `.tmp` — so a
// user file that merely looks similar (`.data.123.tmp`,
// `my.relocated.tmp`, a non-numeric tail) is kept.
func IsBuildScratchFile(name string) bool {
	lower := strings.ToLower(name)
	for _, prefix := range []string{".aixfy-", ".components-order-", ".jetified-"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return isRelocatorTempFile(lower)
}

// isRelocatorTempFile matches exactly what the Java relocator
// leaves behind on a kill: `.<output>.<digits>.tmp`, where the
// output name ends in `.relocated` or `.relocated.jar`
// (relocateArtJar / relocateAarClasses). The digits-only tail is
// what Files.createTempFile appends; anything else in that
// position is not a relocator temp.
func isRelocatorTempFile(lower string) bool {
	if !strings.HasPrefix(lower, ".") || !strings.HasSuffix(lower, ".tmp") {
		return false
	}
	// Strip the leading dot and the ".tmp" suffix.
	middle := lower[1 : len(lower)-len(".tmp")]
	if !strings.Contains(middle, ".relocated.") {
		return false
	}
	tail := middle[strings.LastIndexByte(middle, '.')+1:]
	if tail == "" {
		return false
	}
	for i := 0; i < len(tail); i++ {
		if tail[i] < '0' || tail[i] > '9' {
			return false
		}
	}
	return true
}
