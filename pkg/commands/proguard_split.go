package commands

// ProGuard library/program split (NearbyShare, 2026-11-29).
//
// Root cause, proven from the builds: FP1-1 (c7cdc5e, 2026-11-28)
// re-derives a conflict winner's scope from compile reachability,
// so androidx.core:core 1.2.0 — a transitive of the compile root
// play-services-nearby — newly merges into AndroidRuntime.jar.
// Its AIDL interfaces android.support.v4.app.INotificationSideChannel
// and android.support.v4.os.IResultReceiver were NOT in the merged
// jar on 2026-11-22 (the shipped .aix carries no such classes; the
// AAR shipped whole), and they ARE now (byte-identical to core
// 1.2.0's classes.jar: 542 B / 344 B). MIT's runtime ships the same
// classes in runtime/core.jar — including the $Default
// implementations — so the program jar's copies split each family
// across the ProGuard boundary: the interface is a program class,
// its $Default a library class, and ProGuard refuses to run
// ("library class ...$Default extends or implements program class
// ...", then "Please correct the above warnings first").
//
// The fix strips, before ProGuard runs, exactly the program classes
// ProGuard would refuse: a class that (a) is in the program jar,
// (b) also ships in one of the -libraryjars, and (c) is the
// superclass or an interface of a library class that has NO program
// copy of its own. Condition (c) is what ProGuard actually checks:
// a library class whose supertype resolves to the program copy.
// When the library class itself also has a program copy, ProGuard
// dedupes it (the program copy wins) and there is no violation, so
// its supertypes do not count. Condition (b) is the safety net: a
// stripped class always still resolves from a library jar, so it
// can never vanish from the build — and at MIT app-build time the
// same classes come from MIT's runtime, which the app already has.
//
// Only the ProGuard path strips: R8 tolerates the split (the
// NearbyShare --r8 build passes and ships), and plain/D8 builds
// never run this check — so no other build's .aix changes. For a
// project without the split the strip set is empty and the build
// is byte-identical (AdMob/OneSignal --proguard pins prove it).
// A library jar that cannot be read, or a library class that does
// not parse, contributes nothing — an incomplete strip set just
// leaves ProGuard itself as the backstop, failing loudly as today,
// so a parse failure can never silently drop a class the build
// needs.

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// proguardSplitClasses computes the program-jar classes to strip
// before ProGuard runs: every class in programJar that also ships
// in one of libraryJars and is a superclass or interface of a
// library class with no program copy of its own. libraryJars must
// be the FINAL -libraryjars list (after dedup, android.jar
// shadowing and overlap trimming) — classes ProGuard never sees
// cannot cause its error, and classes it does see are exactly the
// ones in that list. The returned map is keyed by zip entry name
// ("android/support/v4/app/INotificationSideChannel.class").
func proguardSplitClasses(libraryJars []string, programJar string) (map[string]bool, error) {
	programClasses := make(map[string]bool)
	pr, err := zip.OpenReader(programJar)
	if err != nil {
		return nil, fmt.Errorf("failed to read program jar %s for the ProGuard library/program split check: %w", programJar, err)
	}
	for _, f := range pr.File {
		if !f.FileInfo().IsDir() && strings.HasSuffix(f.Name, ".class") {
			programClasses[f.Name] = true
		}
	}
	pr.Close()

	// A library class's supertypes only matter when the library
	// class itself has no program copy: ProGuard dedupes a class
	// present in both jars (the program copy wins), so its
	// supertypes never resolve to the program jar.
	libClasses := make(map[string]bool)
	superTypes := make(map[string]bool)
	for _, jarPath := range libraryJars {
		r, err := zip.OpenReader(jarPath)
		if err != nil {
			continue
		}
		for _, f := range r.File {
			if f.FileInfo().IsDir() || !strings.HasSuffix(f.Name, ".class") {
				continue
			}
			libClasses[f.Name] = true
			if programClasses[f.Name] {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				continue
			}
			data, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				continue
			}
			sup, ifaces, ok := classSuperAndInterfaces(data)
			if !ok {
				continue
			}
			if sup != "" {
				superTypes[sup+".class"] = true
			}
			for _, iface := range ifaces {
				if iface != "" {
					superTypes[iface+".class"] = true
				}
			}
		}
		r.Close()
	}

	strip := make(map[string]bool)
	for name := range programClasses {
		if libClasses[name] && superTypes[name] {
			strip[name] = true
		}
	}
	return strip, nil
}

// stripClassesFromJar rewrites jarPath without the named classes
// (zip entry names, ".class" suffix included), preserving every
// other entry byte-for-byte in order, with the same compression
// method and timestamp the merge wrote. The rewrite is atomic: the
// stripped jar is written to a temp file in the same directory and
// renamed over the original, so a failure mid-write can never
// leave a half-written jar behind.
func stripClassesFromJar(jarPath string, strip map[string]bool) error {
	if len(strip) == 0 {
		return nil
	}
	src, err := zip.OpenReader(jarPath)
	if err != nil {
		return fmt.Errorf("failed to read %s for the ProGuard library/program split strip: %w", jarPath, err)
	}
	defer src.Close()
	dir := filepath.Dir(jarPath)
	tmp, err := os.CreateTemp(dir, ".aixfy-strip-*")
	if err != nil {
		return fmt.Errorf("failed to create temp file for the ProGuard library/program split strip of %s: %w", jarPath, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	zw := zip.NewWriter(tmp)
	for _, f := range src.File {
		if strip[f.Name] {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			zw.Close()
			tmp.Close()
			return fmt.Errorf("failed to read entry %s of %s: %w", f.Name, jarPath, err)
		}
		hdr := &zip.FileHeader{
			Name:     f.Name,
			Method:   f.Method,
			Modified: f.Modified,
		}
		hdr.SetMode(f.Mode())
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			rc.Close()
			zw.Close()
			tmp.Close()
			return err
		}
		if _, err := io.Copy(w, rc); err != nil {
			rc.Close()
			zw.Close()
			tmp.Close()
			return err
		}
		rc.Close()
	}
	if err := zw.Close(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmpName, jarPath); err != nil {
		return fmt.Errorf("failed to install stripped jar over %s: %w", jarPath, err)
	}
	return nil
}

// stripProguardSplitClasses drops from the program jar the classes
// ProGuard would refuse to run with (see proguardSplitClasses),
// warning loudly for each one dropped: the class name, and that
// the library copy in MIT's runtime serves at runtime instead. A
// build without the split strips nothing and is unchanged.
func (bc *BuildCommand) stripProguardSplitClasses(artJarPath string, libraryJars []string) error {
	strip, err := proguardSplitClasses(libraryJars, artJarPath)
	if err != nil {
		return err
	}
	if len(strip) == 0 {
		return nil
	}
	names := make([]string, 0, len(strip))
	for name := range strip {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		bc.lgr.Warn(fmt.Sprintf("Dropping %s from the program jar before ProGuard: it also ships in MIT's runtime library jars and a library class extends or implements it, so ProGuard would refuse to run ('library class extends program class'); the library copy serves at runtime instead", name))
	}
	return stripClassesFromJar(artJarPath, strip)
}
