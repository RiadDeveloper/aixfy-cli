package utils

import "strings"

// IsBuildScratchFile reports whether a file name (base name, no
// directories) is a scratch/temp file left behind by a build step,
// rather than a real build output.
//
// Several build steps write their output to a temp file in the same
// directory and rename it into place on success — the Java
// relocator (`.<output>.<rand>.tmp` next to
// `AndroidRuntime.jar.relocated`, see
// aixfy-relocator/.../Relocator.kt), Go's atomic writers
// (`.aixfy-copy-*`, `.aixfy-jar-*`, `.aixfy-kotlinmod-*`,
// `.aixfy-unzip-*`, `.aixfy-doctor-*`, `.components-order-*`,
// `.jetified-*`). A normal failure deletes the temp file again, but
// a kill mid-step (SIGKILL, runtime restart, power loss) cannot run
// any cleanup, so the temp file survives into the next build.
//
// Such a file must never be treated as build input or shipped in the
// .aix: the staging dir (`.AIXFY/build/raw/`) is zipped wholesale by
// assemble(), so a stale 9 MB relocator temp once inflated a 6 KB
// .aix past the 4 MB Designer limit — and the fingerprint did not
// cover the staging dir, so the poisoned .aix was then reported
// "up to date" and re-published without rebuilding.
//
// The match is deliberately narrow — a known temp suffix or a known
// temp prefix — so a real output (AndroidRuntime.jar,
// components.json, a shared .jar, a staged .so, an asset) can never
// match, even if a user names a file oddly: only the exact `.tmp` /
// `.temp` suffix or the tool's own `.aixfy-` / `.components-order-` /
// `.jetified-` prefixes count. A plain dotfile such as `.gitkeep`
// is not scratch.
func IsBuildScratchFile(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasSuffix(lower, ".tmp") || strings.HasSuffix(lower, ".temp") {
		return true
	}
	for _, prefix := range []string{".aixfy-", ".components-order-", ".jetified-"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}
