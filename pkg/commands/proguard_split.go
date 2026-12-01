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
// (b) also ships in one of MIT's runtime library jars or android.jar
// — the jars the app build will actually have — and (c) is the
// superclass or an interface of a library class that has NO program
// copy of its own. Condition (c) is what ProGuard actually checks:
// a library class whose supertype resolves to the program copy.
// When the library class itself also has a program copy, ProGuard
// dedupes it (the program copy wins) and there is no violation, so
// its supertypes do not count. Condition (b) is the safety net: a
// stripped class always still resolves from a library jar the app
// build has, so it can never vanish from the build — and at MIT
// app-build time the same classes come from MIT's runtime, which
// the app already has. Condition (b) deliberately counts ONLY
// MIT's runtime jars and android.jar: the project's own
// provided_dependencies / compile_time jars are compile-time-only
// (never merged, never staged into the .aix), so a class whose
// only library copy lives in one of those would vanish from the
// shipped .aix while extension code still calls it — a runtime
// NoClassDefFoundError from a build that exited 0 (A-R2). Such a
// class is NOT stripped; ProGuard itself stays the backstop and
// fails loudly, as before this fix existed.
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
	"runtime"
	"sort"
	"strings"
)

// proguardSplitClasses computes the program-jar classes to strip
// before ProGuard runs: every class in programJar that also ships
// in one of the trusted library jars (MIT's runtime jars /
// android.jar — the jars the app build will actually have) and is
// a superclass or interface of a library class with no program
// copy of its own — closed under supertypes (A-R1): once a class
// is stripped it resolves from its library copy, so its own
// supertypes are checked too, repeating until no stripped class's
// supertypes remain program classes. libraryJars must be the FINAL
// -libraryjars list (after dedup, android.jar shadowing and
// overlap trimming) — classes ProGuard never sees cannot cause its
// error, and classes it does see are exactly the ones in that
// list; trustedLibraryJars must be the subset of that same final
// list holding the MIT runtime / android.jar copies. A class whose
// only library copy lives in an untrusted -libraryjar (a user
// provided_dependencies / compile_time jar) is never stripped,
// however good a condition-(c) match it is. The returned map is
// keyed by zip entry name
// ("android/support/v4/app/INotificationSideChannel.class") and
// valued by the trusted jar holding the library copy, so the
// warning can name the actual source jar.
func proguardSplitClasses(libraryJars []string, trustedLibraryJars []string, programJar string) (map[string]string, error) {
	programClasses := make(map[string]bool)
	// progSuper records each program class's own supertypes: the
	// fallback for the fixpoint when a stripped class's library
	// copy cannot be parsed (A-R1).
	progSuper := make(map[string][]string)
	pr, err := zip.OpenReader(programJar)
	if err != nil {
		return nil, fmt.Errorf("failed to read program jar %s for the ProGuard library/program split check: %w", programJar, err)
	}
	for _, f := range pr.File {
		if f.FileInfo().IsDir() || !strings.HasSuffix(f.Name, ".class") {
			continue
		}
		programClasses[f.Name] = true
		rc, err := f.Open()
		if err != nil {
			continue
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			continue
		}
		if sup, ifaces, ok := classSuperAndInterfaces(data); ok {
			progSuper[f.Name] = append(append([]string{}, sup), ifaces...)
		}
	}
	pr.Close()

	trusted := make(map[string]bool, len(trustedLibraryJars))
	for _, jarPath := range trustedLibraryJars {
		trusted[jarPath] = true
	}

	// A library class's supertypes only matter when the library
	// class itself has no program copy: ProGuard dedupes a class
	// present in both jars (the program copy wins), so its
	// supertypes never resolve to the program jar.
	// trustedCopy records, for each class, the trusted jar holding
	// its library copy (first in -libraryjars order). Only a
	// class with a trusted copy may be stripped (A-R2).
	trustedCopy := make(map[string]string)
	// libSuper records the supertypes of a program class's LIBRARY
	// copy (first trusted copy wins): the fixpoint input (A-R1).
	libSuper := make(map[string][]string)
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
			if trusted[jarPath] {
				if _, ok := trustedCopy[f.Name]; !ok {
					trustedCopy[f.Name] = jarPath
				}
			}
			if programClasses[f.Name] {
				// A program class's library copy: its supertypes
				// are what the fixpoint needs once the class is
				// stripped (it then resolves from this copy).
				// Parse the trusted copy only — that is the copy
				// that serves at runtime — first one wins.
				if trusted[jarPath] {
					if _, ok := libSuper[f.Name]; !ok {
						if sup, ifaces, ok := readClassSupers(f); ok {
							libSuper[f.Name] = append(append([]string{}, sup), ifaces...)
						}
					}
				}
				continue
			}
			sup, ifaces, ok := readClassSupers(f)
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

	// Closure / fixpoint (A-R1): stripping a class makes it
	// resolve from its library copy, so its own supertypes must
	// be checked too — a depth-2+ chain (L extends A extends B)
	// strips A and then B, not just A. Repeat until a full pass
	// strips nothing new; each pass strips at least one class or
	// stops, so the loop is bounded by the program-class count.
	// The strip set is order-independent (monotone closure), so
	// map iteration order cannot change the result.
	strip := make(map[string]string)
	for {
		added := false
		for name := range programClasses {
			if _, ok := strip[name]; ok {
				continue
			}
			src, ok := trustedCopy[name]
			if !ok || !superTypes[name] {
				continue
			}
			strip[name] = src
			added = true
			supers, ok := libSuper[name]
			if !ok {
				supers = progSuper[name]
			}
			for _, sup := range supers {
				if sup != "" {
					superTypes[sup+".class"] = true
				}
			}
		}
		if !added {
			break
		}
	}
	return strip, nil
}

// readClassSupers parses one zip entry's superclass + interfaces.
func readClassSupers(f *zip.File) (string, []string, bool) {
	rc, err := f.Open()
	if err != nil {
		return "", nil, false
	}
	data, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return "", nil, false
	}
	return classSuperAndInterfaces(data)
}

// stripClassesFromJar rewrites jarPath without the named classes
// (zip entry names, ".class" suffix included), preserving every
// other entry byte-for-byte in order, with the same compression
// method, timestamp, zip Extra field, Comment and non-UTF8 flag
// the merge wrote (A-R4: the old rewrite rebuilt each header
// from Name/Method/Modified/Mode only, silently dropping Extra
// and Comment). The rewrite is atomic: the stripped jar is
// written to a temp file in the same directory, fsynced, and
// renamed over the original, and the directory is fsynced after
// the rename — so a crash cannot lose the rewrite — and a
// failure mid-write can never leave a half-written jar behind.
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
			Extra:    f.Extra,
			Comment:  f.Comment,
			NonUTF8:  f.NonUTF8,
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
	// Flush the stripped jar to disk before the rename, so the
	// new contents — not just the directory entry — survive a
	// crash (same durability rule as the resolver cache saves).
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("failed to fsync stripped jar %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0644); err != nil {
		return err
	}
	// Close the source jar BEFORE the rename: Go opens files on
	// Windows without FILE_SHARE_DELETE, so renaming over a jar
	// that is still open fails with "Access is denied" there
	// (on Unix the rename works with the file open). Every entry
	// is already copied into the temp file by now, so closing
	// here loses nothing. The deferred Close below stays as the
	// safety net for the early error returns above (a second
	// Close is a harmless error).
	if err := src.Close(); err != nil {
		return fmt.Errorf("failed to close %s before installing the stripped jar: %w", jarPath, err)
	}
	if err := os.Rename(tmpName, jarPath); err != nil {
		return fmt.Errorf("failed to install stripped jar over %s: %w", jarPath, err)
	}
	// Flush the directory entry itself, so the rename survives
	// a crash too. The strip already succeeded at this point;
	// failing loudly here is the honest signal, not a silent
	// durability gap. Windows has no directory fsync:
	// FlushFileBuffers on a directory handle fails with "Access
	// is denied", so the step is Unix-only there (the file
	// itself is already fsynced above).
	if runtime.GOOS != "windows" {
		if dirFile, err := os.Open(dir); err == nil {
			syncErr := dirFile.Sync()
			dirFile.Close()
			if syncErr != nil {
				return fmt.Errorf("failed to fsync directory %s after installing stripped jar over %s: %w", dir, jarPath, syncErr)
			}
		}
	}
	return nil
}

// stripProguardSplitClasses drops from the program jar the classes
// ProGuard would refuse to run with (see proguardSplitClasses),
// warning loudly for each one dropped: the class name, the trusted
// library jar the copy comes from, and that the library copy serves
// at runtime instead. A build without the split strips nothing and
// is unchanged.
func (bc *BuildCommand) stripProguardSplitClasses(artJarPath string, libraryJars []string, trustedLibraryJars []string) error {
	strip, err := proguardSplitClasses(libraryJars, trustedLibraryJars, artJarPath)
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
		bc.lgr.Warn(fmt.Sprintf("Dropping %s from the program jar before ProGuard: it also ships in %s (a library jar the app build already has) and a library class extends or implements it, so ProGuard would refuse to run ('library class extends program class'); the library copy serves at runtime instead", name, filepath.Base(strip[name])))
	}
	stripNames := make(map[string]bool, len(strip))
	for name := range strip {
		stripNames[name] = true
	}
	return stripClassesFromJar(artJarPath, stripNames)
}
