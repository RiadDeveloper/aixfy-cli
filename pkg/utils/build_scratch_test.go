package utils

import "testing"

// A stale relocator temp (`.AndroidRuntime.jar.relocated.<rand>.tmp`)
// once poisoned a real build: it was swept into the .aix and the
// fingerprint did not notice. The predicate below is what the sweep,
// the packager's exclusion and the fingerprint's staging hash all
// share, so it must match every temp shape the tool produces and
// never match a real output.
func TestIsBuildScratchFile(t *testing.T) {
	scratch := []string{
		".AndroidRuntime.jar.relocated.987654321.tmp", // relocator temp (kill mid-relocation)
		".gson-2.10.1.relocated.jar.42.tmp",           // relocator temp for a repackaged AAR jar
		".aixfy-copy-123456",                          // copyFile temp
		".aixfy-jar-123456",                           // replaceJarAtomic temp
		".aixfy-kotlinmod-123",                        // kotlin-module temp
		".aixfy-unzip-123",                            // archive extraction temp
		".aixfy-doctor-123",                           // doctor probe temp
		".components-order-123",                       // components-order temp
		".jetified-123",                               // jetifier temp
	}
	for _, name := range scratch {
		if !IsBuildScratchFile(name) {
			t.Errorf("IsBuildScratchFile(%q) = false, want true", name)
		}
	}
	real := []string{
		"AndroidRuntime.jar",
		"AndroidRuntime.jar.relocated", // the finished relocator output itself
		"components.json",
		"component_build_infos.json",
		"classes.jar",
		"sources.jar",
		"gson-2.10.1.jar",
		"libnative.so",
		"icon.png",
		"my.tmp.jar", // a .tmp infix is not a temp suffix
		".gitkeep",   // a plain dotfile is not scratch
		"tmp",        // no dot, no suffix
		// D-P2-24: a bare .tmp/.temp suffix is a REAL file — a user
		// asset may legitimately be called data.tmp, and the sweep
		// used to delete it out of raw/assets/.
		"foo.tmp",
		"foo.TMP",
		"foo.temp",
		"data.tmp",
		"notes.temp",
		// Dotfile ending in .<digits>.tmp, but with no .relocated.
		// segment: not a relocator temp, a real file.
		".data.123.tmp",
		"my.relocated.tmp",
		// No leading dot: Files.createTempFile always prefixes the
		// relocator temp with ".", so this is not one.
		"AndroidRuntime.jar.relocated.123.tmp",
		// .relocated. segment but a non-numeric tail: the random
		// part createTempFile appends is digits only.
		".AndroidRuntime.jar.relocated.abc.tmp",
	}
	for _, name := range real {
		if IsBuildScratchFile(name) {
			t.Errorf("IsBuildScratchFile(%q) = true, want false", name)
		}
	}
}
