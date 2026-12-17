package utils

import (
	"os"
	"path/filepath"
	"strings"
)

// Trust-store pin for child JVMs (phone bug 2026-12-18).
//
// The bundled Termux OpenJDK ships lib/security/cacerts as an
// absolute symlink into the real Termux app's prefix
// (/data/data/com.termux/files/usr/etc/tls/certs/java/cacerts).
// Inside the Aixfy app that path does not exist, so every HTTPS
// fetch from a JVM — embedded Gradle dependency resolution was
// the one that died on the phone — failed with "the
// trustAnchors parameter must be non-empty". The release bundle
// now materialises a real cacerts into jdk/lib/security/, and
// the tool tree also ships tools/cacerts (the OpenJDK 17 trust
// store, same version as the bundled JDK).
//
// Defence in depth, mirroring the tmpdir pin: in the app
// environment every child JVM gets an explicit
// -Djavax.net.ssl.trustStore pointing at a shipped cacerts
// that exists as a regular non-empty file, so HTTPS never
// depends on the JDK tree's symlink state again. Desktop JVMs
// keep byte-identical argv (their JDK trust store is intact).

// jvmTrustStoreArgs pins the SSL trust store on a child JVM's
// argv in the app environment. A pin already present is never
// duplicated; the --javac bridge shape takes no argv pin
// (everything after --javac is javac's own argv, and javac
// does no network I/O).
func jvmTrustStoreArgs(exe string, args []string, env []string) []string {
	appEnv := false
	if v, ok := lastEnvValue(env, "AIXFY_TERMUX_ENV"); ok && strings.TrimSpace(v) == "1" {
		appEnv = true
	}
	if !appEnv {
		return args
	}
	if !isJVMExe(exe) && !isJVMRunnerExe(exe, env) {
		return args
	}
	if len(args) > 0 && args[0] == "--javac" {
		return args
	}
	for _, a := range args {
		if strings.HasPrefix(a, "-Djavax.net.ssl.trustStore=") ||
			strings.HasPrefix(a, "-J-Djavax.net.ssl.trustStore=") {
			return args
		}
	}
	store := shippedCacerts(env)
	if store == "" {
		return args
	}
	prefix := "-D"
	if jvmExeBase(exe) == "javac" {
		prefix = "-J-D"
	}
	pin := []string{
		prefix + "javax.net.ssl.trustStore=" + store,
		prefix + "javax.net.ssl.trustStorePassword=changeit",
		prefix + "javax.net.ssl.trustStoreType=JKS",
	}
	return append(pin, args...)
}

// shippedCacerts finds a usable shipped trust store: the tool
// tree's tools/cacerts first (present in every install layout,
// desktop and bundle alike), then the bundled JDK's own
// lib/security/cacerts. A candidate counts only as a regular
// non-empty file — a dangling symlink (the original bug) or a
// directory must never be pinned.
func shippedCacerts(env []string) string {
	var roots []string
	if v, ok := lastEnvValue(env, "AIXFY_HOME"); ok && strings.TrimSpace(v) != "" {
		roots = append(roots, strings.TrimSpace(v))
	}
	if v, ok := lastEnvValue(env, "HOME"); ok && strings.TrimSpace(v) != "" {
		roots = append(roots, strings.TrimSpace(v))
	}
	for _, root := range roots {
		for _, rel := range []string{
			filepath.Join("tools", "cacerts"),
			filepath.Join("jdk", "lib", "security", "cacerts"),
		} {
			p := filepath.Join(root, rel)
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
				return p
			}
		}
	}
	return ""
}
