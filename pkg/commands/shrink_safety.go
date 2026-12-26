package commands

import (
	"archive/zip"
	"fmt"
	"io"
	"sort"
	"strings"

	"aixfy/pkg/utils"
)

// Shrink safety net (2026-12-27). R8/ProGuard only follow direct
// references; anything reached by name at runtime — reflection,
// JNI, ServiceLoader, serialization, layout inflation, WebView
// bridges — is invisible to them and used to survive only when
// the author or the library happened to ship a keep rule. The
// rules below cover those shapes generically, the merge now
// carries META-INF/services (it used to drop them, so
// ServiceLoader found nothing even unshrunk), library consumer
// rules are collected by default, and after shrinking the exact
// keeps are verified against the output jar: a kept class that
// is missing fails the build loudly instead of crashing the
// app on a phone. No shrinker can promise perfection against
// arbitrary string-built class names; this makes every known
// shape safe and turns the rest into a loud build failure
// wherever a keep rule named the class.

// shrinkSafetyRules returns the generic keep rules for the
// merged jar at artJarPath. Rules that match nothing cost
// nothing in the output, so the shape rules are unconditional;
// the attribute keeps are gated on reflection-heavy libraries
// actually being merged, because Signature/InnerClasses bytes
// are real size on every other build.
func shrinkSafetyRules(artJarPath string) []string {
	rules := []string{
		"# Shrink safety: shapes reached by name at runtime",
		// JNI: native code looks the class and method up by name.
		"-keepclasseswithmembernames class * {",
		"    native <methods>;",
		"}",
		// Java serialization reads these members reflectively.
		"-keepclassmembers class * implements java.io.Serializable {",
		"    static final long serialVersionUID;",
		"    private static final java.io.ObjectStreamField[] serialPersistentFields;",
		"    private void writeObject(java.io.ObjectOutputStream);",
		"    private void readObject(java.io.ObjectInputStream);",
		"    java.lang.Object writeReplace();",
		"    java.lang.Object readResolve();",
		"}",
		// Parcelable CREATOR is read by name from the class.
		"-keepclassmembers class * implements android.os.Parcelable {",
		"    public static final android.os.Parcelable$Creator CREATOR;",
		"}",
		// Custom views are inflated by class name from layouts.
		"-keep class * extends android.view.View {",
		"    <init>(android.content.Context, android.util.AttributeSet);",
		"}",
		// WebView JavaScript bridges are called by name from JS.
		"-keepclassmembers class * {",
		"    @android.webkit.JavascriptInterface <methods>;",
		"}",
	}
	if artJarPath == "" {
		return rules
	}
	classes, err := jarClassNameSet(artJarPath)
	if err != nil {
		return rules
	}
	// Serialization field annotations: the field name is the
	// wire name, renaming it breaks the payload silently.
	fieldAnnotations := []struct{ cls, rule string }{
		{"com/google/gson/annotations/SerializedName", "-keepclassmembers class * { @com.google.gson.annotations.SerializedName <fields>; }"},
		{"com/fasterxml/jackson/annotation/JsonProperty", "-keepclassmembers class * { @com.fasterxml.jackson.annotation.JsonProperty <fields>; }"},
		{"com/squareup/moshi/Json", "-keepclassmembers class * { @com.squareup.moshi.Json <fields>; }"},
	}
	for _, fa := range fieldAnnotations {
		if classes[fa.cls] {
			rules = append(rules, fa.rule)
		}
	}
	// Reflection-heavy libraries read generic signatures and
	// inner-class structure at runtime (Gson TypeToken,
	// Retrofit service interfaces, Jackson, Moshi).
	for _, prefix := range []string{
		"com/google/gson/", "com/fasterxml/jackson/",
		"com/squareup/moshi/", "retrofit2/",
	} {
		found := false
		for cls := range classes {
			if strings.HasPrefix(cls, prefix) {
				found = true
				break
			}
		}
		if found {
			rules = append(rules,
				"-keepattributes Signature, InnerClasses, EnclosingMethod")
			break
		}
	}
	// ServiceLoader providers named in META-INF/services are
	// loaded by name; keep each provider class whole.
	if providers, err := jarServiceProviders(artJarPath); err == nil {
		var impls []string
		for _, list := range providers {
			impls = append(impls, list...)
		}
		sort.Strings(impls)
		for _, impl := range impls {
			rules = append(rules, "-keep class "+impl+" { *; }")
		}
	}
	return rules
}

// parseServiceProviders reads one META-INF/services file body:
// one provider class per line, '#' comments, blank lines skip.
func parseServiceProviders(data []byte) []string {
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		if name := strings.TrimSpace(line); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// jarServiceProviders returns service name -> provider classes
// from every META-INF/services entry in a jar.
func jarServiceProviders(jarPath string) (map[string][]string, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := make(map[string][]string)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !strings.HasPrefix(f.Name, "META-INF/services/") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		service := strings.TrimPrefix(f.Name, "META-INF/services/")
		out[service] = append(out[service], parseServiceProviders(data)...)
	}
	return out, nil
}

// snapshotServiceEntries captures the META-INF/services entries
// of a jar so they can be restored after shrinking: both
// shrinkers drop resources they were not told about, and a
// services file without its providers (or providers without
// the file) breaks ServiceLoader either way.
func snapshotServiceEntries(jarPath string) (map[string][]byte, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out := make(map[string][]byte)
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !strings.HasPrefix(f.Name, "META-INF/services/") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		out[f.Name] = data
	}
	return out, nil
}

// collectServiceEntry records one META-INF/services entry seen
// during the merge. Several jars can provide the same service;
// their provider lists merge (unique, first-seen order) instead
// of first-jar-wins dropping the rest.
func (bc *BuildCommand) collectServiceEntry(name string, data []byte) {
	if bc.serviceProviders == nil {
		bc.serviceProviders = make(map[string][]string)
		bc.serviceSeen = make(map[string]bool)
	}
	for _, impl := range parseServiceProviders(data) {
		key := name + "\x00" + impl
		if bc.serviceSeen[key] {
			continue
		}
		bc.serviceSeen[key] = true
		bc.serviceProviders[name] = append(bc.serviceProviders[name], impl)
	}
}

// writeServiceEntries writes the merged META-INF/services
// entries into the runtime jar, in sorted service order so the
// output is reproducible.
func (bc *BuildCommand) writeServiceEntries(zw *zip.Writer, compressMethod uint16) error {
	if len(bc.serviceProviders) == 0 {
		return nil
	}
	names := make([]string, 0, len(bc.serviceProviders))
	for name := range bc.serviceProviders {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		data := []byte(strings.Join(bc.serviceProviders[name], "\n") + "\n")
		hdr := &zip.FileHeader{Name: name, Method: compressMethod}
		hdr.SetModTime(utils.ReproducibleTime())
		if compressMethod == zip.Store {
			setStoredHeaderSizes(hdr, data)
		}
		var w io.Writer
		var err error
		if compressMethod == zip.Store {
			w, err = zw.CreateRaw(hdr)
		} else {
			w, err = zw.CreateHeader(hdr)
		}
		if err != nil {
			return err
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
	}
	return nil
}

// exactKeepClasses extracts the class names that -keep rules
// name exactly (no wildcards): those classes must survive
// shrinking under their original name, by construction.
func exactKeepClasses(rules []string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, rule := range rules {
		for _, line := range strings.Split(rule, "\n") {
			fields := strings.Fields(strings.TrimSpace(line))
			// -keep class com.example.Foo { *; }
			// -keep class com.example.Foo
			if len(fields) < 3 || fields[0] != "-keep" || fields[1] != "class" {
				continue
			}
			name := fields[2]
			if strings.ContainsAny(name, "*?") || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// verifyShrunkJar checks that every exactly-kept class that
// went into the shrinker is still in the output jar under its
// original name. A missing one means the shrinker dropped or
// renamed a class something reaches by name — fail the build
// here, with the names, instead of shipping a crash.
func verifyShrunkJar(preClasses map[string]bool, postJarPath string, rules []string) error {
	post, err := jarClassNameSet(postJarPath)
	if err != nil {
		return fmt.Errorf("could not verify the shrunk jar: %w", err)
	}
	var missing []string
	for _, dotted := range exactKeepClasses(rules) {
		internal := strings.ReplaceAll(dotted, ".", "/")
		if preClasses[internal] && !post[internal] {
			missing = append(missing, dotted)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("the shrinker dropped or renamed %d kept class(es) that are reached by name at runtime: %s — refusing to ship an extension that would crash; add a keep rule for them in src/proguard-rules.pro or build without shrinking",
			len(missing), strings.Join(missing, ", "))
	}
	return nil
}

// jarConsumerRules reads a library jar's own consumer keep
// rules (META-INF/proguard/*.pro, the AGP convention for plain
// jars). Returns rule texts in entry order.
func jarConsumerRules(jarPath string) ([]string, error) {
	zr, err := zip.OpenReader(jarPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	var out []string
	for _, f := range zr.File {
		if f.FileInfo().IsDir() ||
			!strings.HasPrefix(f.Name, "META-INF/proguard/") ||
			!strings.HasSuffix(f.Name, ".pro") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		if text := strings.TrimSpace(string(data)); text != "" {
			out = append(out, text)
		}
	}
	return out, nil
}

// captureShrinkState records the pre-shrink class set, the
// final rules and the services entries for the post-shrink
// verification and restore. Best-effort: a scan failure leaves
// the fields empty and verification simply has nothing to
// check — the shrinker fails loudly on a bad jar itself.
func (bc *BuildCommand) captureShrinkState(artJarPath string, rules []string) {
	bc.shrinkRules = rules
	bc.shrinkPreClasses, _ = jarClassNameSet(artJarPath)
	bc.shrinkServices, _ = snapshotServiceEntries(artJarPath)
}

// finishShrinkSafety restores the services entries the
// shrinker dropped and verifies every exactly-kept class
// survived under its original name.
func (bc *BuildCommand) finishShrinkSafety(artJarPath string) error {
	if len(bc.shrinkServices) > 0 {
		if err := restoreKotlinModuleEntries(artJarPath, bc.shrinkServices); err != nil {
			return fmt.Errorf("failed to restore META-INF/services entries after shrinking: %w", err)
		}
	}
	if len(bc.shrinkPreClasses) > 0 {
		if err := verifyShrunkJar(bc.shrinkPreClasses, artJarPath, bc.shrinkRules); err != nil {
			return err
		}
	}
	return nil
}
