package commands

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
	"aixfy/pkg/utils"
)

// AARs with resources need different handling from plain JARs.
//
// An AAR's classes can join AndroidRuntime.jar, but its resources
// (res/, assets/, jni/, libs/) cannot — they are not classes, and
// dropping them breaks the library at runtime (its R references point
// at resources that are not there). Rush ships such AARs whole, and so
// does Aixfy: an AAR that carries anything beyond classes.jar and its
// manifest ships as <package>/aars/<file>.aar inside the .aix, and
// App Inventor compiles its resources at app build time (see
// AttachAarLibs in appinventor-sources). Its classes stay out of
// AndroidRuntime.jar, or the app build would see them twice.
//
// The .aix tells App Inventor about the shipped AARs through the
// "libraries" field of component_build_infos.json (see
// ExternalComponentGenerator in appinventor-sources): every component
// entry lists the shipped AAR file names, and the build server attaches
// each one once per app (deduped by package name).
//
// AARs without resources keep the old behavior: their classes merge
// into AndroidRuntime.jar, and relocation applies to them. Shipped
// AARs keep their original package names (they are the "shared" kind);
// relocating inside a shipped AAR is a follow-up.
//
// With optimize_aars (config `optimize_aars: true`) the shipped AARs
// go resource-only instead: their classes join AndroidRuntime.jar like
// every other dependency, and the staged copy drops classes.jar (plus
// build-only files such as inspector.jar, lint.jar and the license
// texts). That is safe because App Inventor already handles AARs
// without classes.jar — its own bundled libraries ship that way, and
// GenerateClasses skips a null classes.jar while AttachAarLibs still
// explodes the AAR for its resources. The classes reach the app build
// once, through the extension's AndroidRuntime.jar (compile classpath
// and dex), instead of twice (jar + AAR). Repackaged AARs are the one
// exception: their relocated classes live only inside the AAR, so they
// always ship whole.

// aarHasResources reports whether an extracted AAR carries anything
// beyond classes.jar and AndroidManifest.xml.
func aarHasResources(extractedDir string) bool {
	for _, sub := range []string{"res", "assets", "jni", "libs"} {
		if dirHasEntries(filepath.Join(extractedDir, sub)) {
			return true
		}
	}
	if info, err := os.Stat(filepath.Join(extractedDir, "R.txt")); err == nil && info.Size() > 0 {
		return true
	}
	return false
}

func dirHasEntries(path string) bool {
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) > 0
}

// extractedAarDir finds where an AAR was unpacked. Remote AARs are
// extracted next to the artifact file; local AARs (from deps/) under the
// build's extracted-aars directory. It returns "" when neither exists.
// This is the one layout lookup for AAR extractions: the manifest
// merger (C2) and the ProGuard-rule collector (C3) must use it too,
// never the sibling-directory computation — that layout is only true
// for remote AARs, and both sites silently skipped local AARs.
func extractedAarDirFor(fs *services.FileService, art resolver.Artifact) string {
	name := strings.TrimSuffix(filepath.Base(art.ArtifactFile), filepath.Ext(art.ArtifactFile))
	remote := filepath.Join(filepath.Dir(art.ArtifactFile), name)
	if _, err := os.Stat(filepath.Join(remote, "AndroidManifest.xml")); err == nil {
		return remote
	}
	// Local AARs extract under BuildAarsDir with the disambiguated
	// name (see resolver.LocalAarExtractName); the plain stem is
	// still probed for extractions made before that existed.
	if rel, err := filepath.Rel(fs.LocalDepsDir(), art.ArtifactFile); err == nil && !strings.HasPrefix(rel, "..") {
		local := filepath.Join(fs.BuildAarsDir(), resolver.LocalAarExtractName(rel))
		if _, err := os.Stat(filepath.Join(local, "AndroidManifest.xml")); err == nil {
			return local
		}
	}
	local := filepath.Join(fs.BuildAarsDir(), name)
	if _, err := os.Stat(filepath.Join(local, "AndroidManifest.xml")); err == nil {
		return local
	}
	return ""
}

func (bc *BuildCommand) extractedAarDir(art resolver.Artifact) string {
	return extractedAarDirFor(bc.fs, art)
}

// stageShippedAars copies the resource-bearing AARs into the raw build
// directory, so the .aix packager writes them as
// <package>/aars/<file>.aar — exactly where App Inventor looks for
// them. Any aars/ left over from a previous build are cleared first.
// With optimize_aars the staged copy is resource-only (see stripAar);
// repackaged AARs always ship whole, because their relocated classes
// live only inside the AAR. Shared AARs (config `shared_deps:`) are
// the other exception, for the same reason — their classes live only
// inside the AAR by design.
func (bc *BuildCommand) stageShippedAars(cfg *config.Config) error {
	aarsDir := filepath.Join(bc.fs.BuildRawDir(), "aars")
	if err := os.RemoveAll(aarsDir); err != nil {
		return err
	}
	if len(bc.shippedAars) == 0 {
		return nil
	}
	if err := os.MkdirAll(aarsDir, 0755); err != nil {
		return err
	}
	// Two shipped AARs with the same file name would stage to the
	// same aars/<name>.aar and the second would silently overwrite
	// the first — the .aix would ship one library's resources
	// under the other's name. Fail loudly naming both paths
	// instead. The key is lowercased: on a case-insensitive
	// filesystem Foo.aar and foo.aar are the same staged file.
	seenBasenames := make(map[string]string, len(bc.shippedAars))
	// optimizedAars collects the stripped AARs for the one-line
	// summary after the loop: one "Optimized AAR" line per AAR
	// was 18 near-identical lines per AdMob build. The full list
	// stays at debug level. A bare-<id> fix still logs per file:
	// it is rare and actionable, not routine.
	var optimizedAars []string
	for _, aar := range bc.shippedAars {
		base := filepath.Base(aar)
		if prev, ok := seenBasenames[strings.ToLower(base)]; ok {
			return fmt.Errorf("two shipped AARs have the same file name %q (%s and %s) — they would both stage as aars/%s and one would silently overwrite the other; rename one of them (different versions of the same artifact, or two artifacts sharing a file name)", base, prev, aar, base)
		}
		seenBasenames[strings.ToLower(base)] = aar
	}
	// Stage in parallel (speed round 2026-12-16): each AAR
	// stages to its own dest (basename collisions were rejected
	// above), and the per-AAR work — native-lib validation,
	// values scan, copy/strip rewrite — is independent. Log
	// lines and the first error are replayed in shipped order
	// after the join, so output reads exactly as the serial
	// loop's did. AdMob stages 18 AARs; serial was 117ms
	// sandbox.
	type stageResult struct {
		warns     []string
		optimized bool
		fixed     bool
		err       error
	}
	results := make([]stageResult, len(bc.shippedAars))
	parallelCacheWork(len(bc.shippedAars), func(i int) {
		aar := bc.shippedAars[i]
		res := &results[i]
		// D-R1: a .so inside a shipped AAR gets the same 16 KB
		// alignment check the extension's own native.jni_libs
		// get (checkELFMatchesABI) — an AAR's .so used to sail
		// through build and apk untouched and crash on 16 KB
		// page-size devices. A misaligned .so fails the build
		// here, naming the AAR; a .so under an ABI the test
		// APK does not ship only warns (it is dropped at apk
		// time, loudly — see inspectAarSoEntries).
		warns, err := validateAarNativeLibs(aar)
		if err != nil {
			res.err = err
			return
		}
		res.warns = warns
		dest := filepath.Join(aarsDir, filepath.Base(aar))
		// Repackaged AARs always ship whole (their relocated classes
		// live only inside the AAR); membership in the repackaged set
		// decides this, not a ".repacked." substring in the name.
		// Shared AARs (config `shared_deps:`) ship whole too: their
		// classes live only inside the AAR by design — merging them
		// into AndroidRuntime.jar would defeat the whole point.
		if cfg.OptimizeAars && !bc.repackedAarPaths[aar] && !bc.sharedAarPaths[aar] {
			if err := stripAar(aar, dest); err != nil {
				res.err = fmt.Errorf("failed to optimize AAR %s: %w", aar, err)
				return
			}
			res.optimized = true
			return
		}
		// Plain copy — but a values XML file carrying a bare <id>
		// would fail App Inventor's aapt (the merger copies the
		// node verbatim), so such an AAR goes through the zip-stream
		// rewrite instead. Every other AAR is copied byte-identical.
		// The scan reads each values XML once and hands the bytes
		// to the rewrite (7th/B-IMP: the old code read them a
		// second time inside fixAarIds).
		valuesData, needsFix, err := scanAarValues(aar)
		if err != nil {
			res.err = fmt.Errorf("failed to inspect AAR %s: %w", aar, err)
			return
		}
		if needsFix {
			if err := fixAarIdsWithValues(aar, dest, valuesData); err != nil {
				res.err = fmt.Errorf("failed to fix short ids in AAR %s: %w", aar, err)
				return
			}
			res.fixed = true
			return
		}
		if err := copyFile(aar, dest); err != nil {
			res.err = fmt.Errorf("failed to stage AAR %s: %w", aar, err)
		}
	})
	for i, res := range results {
		for _, w := range res.warns {
			bc.lgr.Warn(w)
		}
		if res.err != nil {
			return res.err
		}
		if res.optimized {
			optimizedAars = append(optimizedAars, filepath.Base(bc.shippedAars[i]))
		}
		if res.fixed {
			bc.lgr.Info(fmt.Sprintf("Fixed bare <id> in AAR: %s", filepath.Base(bc.shippedAars[i])))
		}
	}
	if len(optimizedAars) > 0 {
		bc.lgr.Info(fmt.Sprintf("Optimized %d shipped AAR(s) to resource-only (classes already in AndroidRuntime.jar)", len(optimizedAars)))
		bc.lgr.Dbg("Optimized AARs: " + strings.Join(optimizedAars, ", "))
	}
	return nil
}

// optimizeAarDrop lists the AAR entries that carry no runtime value
// and are dropped from a shipped AAR when optimize_aars is on. The
// classes live in AndroidRuntime.jar instead (see
// mergeToAndroidRuntimeJar); the inspector/lint jars and license texts
// are build-time artefacts. Everything else — AndroidManifest.xml,
// R.txt, public.txt, proguard.txt, res/, assets/, jni/, libs/,
// META-INF/ — ships untouched, so the build server still gets the
// AAR's resources, manifest and resource table.
var optimizeAarDrop = map[string]bool{
	"classes.jar":               true,
	"inspector.jar":             true,
	"lint.jar":                  true,
	"third_party_licenses.txt":  true,
	"third_party_licenses.json": true,
}

// copyAarEntries copies an AAR zip to dest, dropping the entries in
// drop (nil drops nothing) and rewriting bare <id> elements in values
// XML files to the long <item type="id"> form (see fixShortIds).
// preRead, when non-nil, holds values-XML bytes already read by the
// caller (scanAarValues): those entries are used as-is instead of
// being decompressed a second time (7th/B-IMP). Entries absent from
// preRead are read normally, so stripAar (preRead nil) is unchanged.
// Entry order, Unix mode bits (minus setuid/setgid/sticky, which must
// never survive into a shipped artifact) and entry comments are
// preserved, and every entry is stamped with the reproducible build
// time, so the output is byte-identical across runs. Entries that
// carry no bare <id> are copied byte-for-byte — original compression
// method, extra fields and compressed stream — so Stored entries
// (typically .so files under jni/, often with alignment extras) stay
// Stored with their extras; only values-XML entries that actually
// changed are re-deflated.
func copyAarEntries(src, dest string, drop map[string]bool, preRead map[string][]byte) error {
	in, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(out)
	for _, f := range in.File {
		if drop[f.Name] {
			continue
		}
		// Preserve the entry's Unix mode (executable scripts,
		// read-only files) from the high 16 bits of ExternalAttrs,
		// minus setuid/setgid/sticky (0o7000). The entry must also be
		// marked Unix-created (CreatorVersion high byte 3), or
		// readers ignore ExternalAttrs entirely and report 0666.
		mode := f.ExternalAttrs &^ (0o7000 << 16)
		ver := f.CreatorVersion & 0xff
		if ver == 0 {
			ver = 20
		}
		creator := ver | 3<<8
		// Fixed timestamp, not f.Modified: a build must be
		// byte-identical no matter when it runs.
		if strings.HasSuffix(f.Name, "/") {
			// Directory entries carry no data: the 2-byte Deflate
			// stream in the source is just the empty-stream marker,
			// and CreateRaw hands back a dirWriter that rejects any
			// write ("zip: write to directory"). Emit them as empty
			// entries via CreateHeader (which forces Store and clears
			// the sizes), as the pre-A5 code did.
			hdr := &zip.FileHeader{
				Name:          f.Name,
				Method:        zip.Deflate,
				Comment:       f.Comment,
				ExternalAttrs: mode,
			}
			hdr.CreatorVersion = creator
			hdr.SetModTime(utils.ReproducibleTime())
			if _, err := zw.CreateHeader(hdr); err != nil {
				zw.Close()
				out.Close()
				return err
			}
			continue
		}
		var data []byte
		changed := false
		if isValuesXML(f.Name) {
			// Only values XML can carry a bare <id>; read it to
			// find out whether it actually changes — or reuse
			// bytes the caller already read (scanAarValues), so
			// the entry is decompressed once, not twice.
			if pre, ok := preRead[f.Name]; ok {
				data = pre
			} else {
				rc, err := f.Open()
				if err != nil {
					zw.Close()
					out.Close()
					return err
				}
				data, err = io.ReadAll(rc)
				rc.Close()
				if err != nil {
					zw.Close()
					out.Close()
					return err
				}
			}
			// A real bare <id> element only — the same
			// element/comment-aware check aarNeedsIdFix uses, so
			// <identifier> or a commented-out <id> does not
			// trigger a needless rewrite of the entry.
			if bareIDElementRe.Match(xmlCommentRe.ReplaceAll(data, nil)) {
				data, err = fixShortIds(data)
				if err != nil {
					zw.Close()
					out.Close()
					return err
				}
				changed = true
			}
		}
		if !changed {
			// Copy the entry's compressed stream verbatim (CreateRaw
			// + OpenRaw): the method, extra fields and compressed
			// bytes survive untouched. The header's ZIP64 extra is
			// dropped — it carries sizes the writer recomputes, and
			// a stale copy would corrupt the entry.
			raw, err := f.OpenRaw()
			if err != nil {
				zw.Close()
				out.Close()
				return err
			}
			hdr := &zip.FileHeader{
				Name:               f.Name,
				Method:             f.Method,
				CRC32:              f.CRC32,
				CompressedSize64:   f.CompressedSize64,
				UncompressedSize64: f.UncompressedSize64,
				ExternalAttrs:      mode,
				CreatorVersion:     creator,
				Comment:            f.Comment,
				Extra:              stripZip64Extra(f.Extra),
			}
			hdr.SetModTime(utils.ReproducibleTime())
			w, err := zw.CreateRaw(hdr)
			if err != nil {
				zw.Close()
				out.Close()
				return err
			}
			if _, err := io.Copy(w, raw); err != nil {
				zw.Close()
				out.Close()
				return err
			}
			continue
		}
		hdr := &zip.FileHeader{
			Name:          f.Name,
			Method:        zip.Deflate,
			Comment:       f.Comment,
			ExternalAttrs: mode,
		}
		hdr.CreatorVersion = creator
		hdr.SetModTime(utils.ReproducibleTime())
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			zw.Close()
			out.Close()
			return err
		}
		if _, err := w.Write(data); err != nil {
			zw.Close()
			out.Close()
			return err
		}
	}
	if err := zw.Close(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// stripZip64Extra drops ZIP64 extra fields (tag 0x0001) from a zip
// entry's extra block, keeping every other field (e.g. the alignment
// extra on .so entries). A ZIP64 field carries sizes the writer
// recomputes when the entry is copied raw, so a stale copy would
// corrupt the entry.
func stripZip64Extra(extra []byte) []byte {
	if len(extra) < 4 {
		return extra
	}
	// Fast path: no ZIP64 field present, keep the block as-is.
	hasZip64 := false
	for rest := extra; len(rest) >= 4; {
		tag := uint16(rest[0]) | uint16(rest[1])<<8
		size := int(uint16(rest[2]) | uint16(rest[3])<<8)
		if len(rest) < 4+size {
			break
		}
		if tag == 0x0001 {
			hasZip64 = true
			break
		}
		rest = rest[4+size:]
	}
	if !hasZip64 {
		return extra
	}
	out := make([]byte, 0, len(extra))
	for rest := extra; len(rest) >= 4; {
		tag := uint16(rest[0]) | uint16(rest[1])<<8
		size := int(uint16(rest[2]) | uint16(rest[3])<<8)
		if len(rest) < 4+size {
			break
		}
		if tag != 0x0001 {
			out = append(out, rest[:4+size]...)
		}
		rest = rest[4+size:]
	}
	return out
}

// isValuesXML reports whether an AAR entry path is a values XML file
// (res/values/, res/values-v21/, res/values-night/, …). Only values
// files can carry the bare <id> elements App Inventor's aapt rejects.
func isValuesXML(name string) bool {
	if !strings.HasPrefix(name, "res/") || !strings.HasSuffix(name, ".xml") {
		return false
	}
	rest := strings.TrimPrefix(name, "res/")
	dir := strings.SplitN(rest, "/", 2)[0]
	return strings.SplitN(dir, "-", 2)[0] == "values"
}

// scanAarValues reads every values XML file in an AAR once and
// reports whether any of them carries a bare <id> element, along
// with the bytes that were read — so the plain-copy staging path
// can hand them straight to the rewrite instead of decompressing
// each values file a second time (7th/B-IMP: aarNeedsIdFix +
// fixAarIds used to read them twice).
//
// The match is a real element start only: "<id" followed by
// whitespace, ">" or "/" — so <identifier>, <idfoo> and friends
// never trigger it. XML comments are stripped first, so a
// commented-out <id> does not trigger it either. (A literal "<id"
// inside CDATA still would; values files do not use CDATA, and
// the rewrite itself is tokenizer-based, so the worst case is a
// needless rewrite of that one file, not a wrong one.)
var bareIDElementRe = regexp.MustCompile(`<id(?:\s|>|/)`)
var xmlCommentRe = regexp.MustCompile(`(?s)<!--.*?-->`)

func scanAarValues(path string) (values map[string][]byte, needsFix bool, err error) {
	in, err := zip.OpenReader(path)
	if err != nil {
		return nil, false, err
	}
	defer in.Close()
	values = make(map[string][]byte)
	for _, f := range in.File {
		if !isValuesXML(f.Name) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, false, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, false, err
		}
		values[f.Name] = data
		if bareIDElementRe.Match(xmlCommentRe.ReplaceAll(data, nil)) {
			needsFix = true
		}
	}
	return values, needsFix, nil
}

// aarNeedsIdFix reports whether an AAR contains a bare <id> element
// in any values XML file. Only such AARs need the zip-stream rewrite
// in the plain-copy staging path; every other AAR ships
// byte-identical.
func aarNeedsIdFix(path string) (bool, error) {
	_, needsFix, err := scanAarValues(path)
	return needsFix, err
}

// stripAar rewrites an AAR without the optimizeAarDrop entries.
// Values XML files also get the bare-<id> fix (see fixShortIds).
func stripAar(src, dest string) error {
	return copyAarEntries(src, dest, optimizeAarDrop, nil)
}

// fixAarIds rewrites an AAR, keeping every entry, but converting bare
// <id> elements in values XML files to the long <item type="id">
// form (see fixShortIds). Used for the plain-copy staging path; the
// optimize path gets the same treatment inside stripAar.
func fixAarIds(src, dest string) error {
	return copyAarEntries(src, dest, nil, nil)
}

// fixAarIdsWithValues is fixAarIds over values-XML bytes the caller
// already read (scanAarValues): the rewrite reuses them instead of
// decompressing each values file a second time (7th/B-IMP).
func fixAarIdsWithValues(src, dest string, valuesData map[string][]byte) error {
	return copyAarEntries(src, dest, nil, valuesData)
}

// updateBuildInfosLibraries adds the shipped AAR file names — plus the
// shared plain-JAR file names (config `shared_deps:`, staged under
// files/ by stageSharedJars) — to the "libraries" field of every
// component in component_build_infos.json, so App Inventor attaches
// them at app build time. MIT reads AAR entries from <package>/aars/
// (AttachAarLibs) and JAR entries from <package>/files/
// (GenerateClasses); the file name alone is what the field carries
// for both kinds (see shared_deps.go).
//
// The key is written ALWAYS, even when nothing ships: App Inventor's
// ExternalComponentGenerator reads it with getJSONArray("libraries"),
// which throws when the key is missing — a real App Inventor
// extension's build infos always carry "libraries": [] at minimum
// (see aiplayapp's bundled CompanionExtras in appinventor-sources).
// Leaving the key out would break the app build for every extension
// that ships no AARs.
func (bc *BuildCommand) updateBuildInfosLibraries() error {
	path := filepath.Join(bc.fs.BuildRawDir(), "files", "component_build_infos.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read component_build_infos.json: %w", err)
	}
	var infos []map[string]interface{}
	if err := json.Unmarshal(data, &infos); err != nil {
		return fmt.Errorf("failed to parse component_build_infos.json: %w", err)
	}
	names := make([]interface{}, 0, len(bc.shippedAars)+len(bc.sharedJarNames))
	for _, aar := range bc.shippedAars {
		names = append(names, filepath.Base(aar))
	}
	for _, jar := range bc.sharedJarNames {
		names = append(names, jar)
	}
	// Sorted, so the file is identical across builds even if the
	// staging order ever changes.
	sort.Slice(names, func(i, j int) bool { return names[i].(string) < names[j].(string) })
	for i, info := range infos {
		// The processor may already have written @UsesLibraries
		// names into "libraries": keep them, in their order, and
		// append the shipped names after — never replace the array
		// wholesale, or every annotation-declared library would
		// silently vanish from the build info.
		merged := make([]interface{}, 0, len(names)+4)
		seen := make(map[string]bool)
		// FP2-17: a "libraries" value that exists but is not an
		// array must fail, not be silently dropped — the old
		// `if cur, ok := ...; ok` skipped it and wrote only the
		// shipped names, discarding the annotation-declared
		// libraries without a word. Same rule as
		// appendToMetadataArrays (metadata.go).
		if raw, ok := info["libraries"]; ok {
			cur, isArr := raw.([]interface{})
			if !isArr {
				name, _ := info["type"].(string)
				if name == "" {
					name = fmt.Sprintf("component %d", i)
				}
				return fmt.Errorf("cannot merge shipped libraries: field \"libraries\" of %s in component_build_infos.json is not an array — refusing to discard the annotation-declared libraries", name)
			}
			for _, e := range cur {
				if s, ok := e.(string); ok && !seen[s] {
					seen[s] = true
					merged = append(merged, s)
				}
			}
		}
		for _, n := range names {
			if !seen[n.(string)] {
				seen[n.(string)] = true
				merged = append(merged, n)
			}
		}
		info["libraries"] = merged
	}
	// No HTML escaping (marshalMetadataJSON): mergeResXmls and
	// mergeAppAssets write this same file with escaping off, and
	// MarshalIndent would turn the literal "<" in xmls strings into
	// \u003c after this step.
	out, err := marshalMetadataJSON(infos)
	if err != nil {
		return err
	}
	return replaceFileAtomic(path, out)
}
