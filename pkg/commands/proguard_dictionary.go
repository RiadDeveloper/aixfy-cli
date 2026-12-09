package commands

// ProGuard `R` obfuscation dictionary (AdMob --proguard, 2026-12-03).
//
// Root cause, pinned by the 2026-12-02 late review and reproduced on
// a synthetic jar: ProGuard renames arbitrary classes to the short
// name `R` — e.g. `androidx.work.R extends androidx.work.Q` (a real
// WorkManager class), `com.riaddeveloper.admob.R implements
// java.lang.Runnable`, `com.google.android.gms.ads.internal.client.R`
// (an AIDL stub). No AAR ships an R class and the build generates no
// R.java; the colliding classes are ProGuard-obfuscated real classes
// that happen to be named `R`. The --proguard AdMob .aix holds 7 such
// `R.class` files. `aixfy apk` then generates the real resource `R`
// classes from the shipped AARs' R.txt into the same packages
// (generateApkLibraryRClasses), and D8 fails with
// "Type androidx.work.R is defined multiple times".
//
// A keep rule can NOT fix this — proven on the synthetic jar, not
// assumed: `-keep class **.R`, `-keepnames class **.R`, and the
// package-scoped `-keepnames class androidx.work.R` all still leave
// another class in the same package renamed to `R`. Keep rules keep
// the name of a class that already has it; they do not reserve the
// name against the obfuscator assigning it to a different class.
//
// What does reserve it is the obfuscation dictionary: ProGuard draws
// obfuscated class names from `-classobfuscationdictionary` in file
// order, per package, and falls back to its own generated names only
// once the file is exhausted. A dictionary holding every short name
// ProGuard would generate, in ProGuard's own short-names-first
// order, except exactly `R`, makes `R` unassignable: the class that
// would have become `R` takes the next name instead (`S`, verified
// on the synthetic jar), every other class keeps the name it would
// have had, member names are untouched (this is the class-only
// dictionary, not `-obfuscationdictionary`), and shrinking is
// unaffected — only one name leaves the pool. The dictionary covers
// lengths 1–3 (203,163 names); the largest package in the AdMob
// merged jar holds 450 classes, so exhaustion — and the fallback
// that could reintroduce `R` — is not a realistic concern.
//
// Only the ProGuard path gets the dictionary (execProGuard): R8
// needs no fix. R8's generated names use lowercase letters and
// digits only (`a`..`z`, `a0`..`z0`, `a1`.. — verified on the same
// synthetic jar), so it can never produce an uppercase `R`, and the
// --r8 AdMob .aix holds zero `R.class` files. Feeding the dictionary
// to R8 would only change its (pinned) output for no benefit, so
// the shared rule set in gatherProguardRules is left untouched.

import (
	"os"
	"path/filepath"
	"strings"
)

// proguardDictionaryFirstChars is the alphabet for the first
// character of an obfuscated class name: a letter, never a digit
// (a Java identifier cannot start with a digit). Ordered the way
// ProGuard generates names: lowercase first, then uppercase.
const proguardDictionaryFirstChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

// proguardDictionaryRestChars is the alphabet for the remaining
// characters: letters plus digits.
const proguardDictionaryRestChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// proguardDictionaryMaxLen is the longest name in the dictionary.
// Lengths 1–3 give 52 + 52*62 + 52*62*62 - 1 ("R" excluded) =
// 203,163 names, far more than any package holds.
const proguardDictionaryMaxLen = 3

// proguardClassObfuscationDictionary returns the class-obfuscation
// dictionary for a ProGuard run: every short name ProGuard would
// otherwise generate, shortest first, except exactly "R". The order
// is ProGuard-like (short names first, `a`..`z` then `A`..`Z`)
// rather than ProGuard-exact for the longer names — the order only
// decides which class gets which short name, never correctness;
// what matters is that "R" is absent and the pool is far larger
// than any package. The result is deterministic.
func proguardClassObfuscationDictionary() []string {
	names := make([]string, 0, 203163)
	var build func(prefix string, length int)
	build = func(prefix string, length int) {
		if length == 0 {
			if prefix != "R" {
				names = append(names, prefix)
			}
			return
		}
		chars := proguardDictionaryRestChars
		if prefix == "" {
			chars = proguardDictionaryFirstChars
		}
		for i := 0; i < len(chars); i++ {
			build(prefix+string(chars[i]), length-1)
		}
	}
	for length := 1; length <= proguardDictionaryMaxLen; length++ {
		build("", length)
	}
	return names
}

// writeProguardClassDictionary writes the dictionary to
// <dir>/proguard-class-dictionary.txt and returns its absolute path
// for the `-classobfuscationdictionary` rule. The file is a build
// intermediate: the caller removes it once ProGuard has run. (The
// effective rules file next to it is kept on purpose — see
// execProGuard.)
func writeProguardClassDictionary(dir string) (string, error) {
	path := filepath.Join(dir, "proguard-class-dictionary.txt")
	content := strings.Join(proguardClassObfuscationDictionary(), "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		return "", err
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return abs, nil
}
