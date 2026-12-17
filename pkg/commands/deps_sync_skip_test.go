package commands

import (
	"slices"
	"testing"

	"aixfy/pkg/config"
	"aixfy/pkg/services"
)

// Zero-dependency skip (UX round item 4): a fresh project with no
// remote roots must never pay for a resolver cold start. These
// tests pin the skip decision — what counts as "no dependencies" —
// and the Gradle flags the streamed run uses. The end-to-end proof
// (a fresh zero-dependency build spawns no Gradle JVM) is verified
// live, not here: it needs a real tool tree and a Gradle launcher.

func TestProjectSyncCoordsEmpty(t *testing.T) {
	compile, provided := projectSyncCoords(config.NewDefaultConfig())
	if len(compile) != 0 || len(provided) != 0 {
		t.Fatalf("projectSyncCoords(default) = (%v, %v), want both empty", compile, provided)
	}
}

func TestProjectSyncCoordsMixed(t *testing.T) {
	cfg := config.NewDefaultConfig()
	cfg.Dependencies = []string{
		"com.google.code.gson:gson:2.10.1",
		"mylib.jar",  // local: resolves from deps/, never synced
		"mylib2.aar", // local AAR: same
	}
	cfg.SharedDeps = []string{"com.squareup.okhttp3:okhttp:4.10.0"}
	cfg.ProvidedDependencies = []string{"com.example:provided-lib:1.0"}
	cfg.CompileTime = []string{"com.example:compile-only:1.0"}
	cfg.Override = []string{"com.example:provided-lib:2.0"}

	compile, provided := projectSyncCoords(cfg)
	// The override replaces provided-lib 1.0 with 2.0, so the 1.0
	// root drops from the provided list and only 2.0 stays.
	wantCompile := []string{
		"com.google.code.gson:gson:2.10.1",
		"com.squareup.okhttp3:okhttp:4.10.0",
	}
	wantProvided := []string{
		"com.example:compile-only:1.0",
		"com.example:provided-lib:2.0",
	}
	if !slices.Equal(compile, wantCompile) {
		t.Fatalf("compile = %v, want %v", compile, wantCompile)
	}
	if !slices.Equal(provided, wantProvided) {
		t.Fatalf("provided = %v, want %v", provided, wantProvided)
	}
}

func TestProjectSyncCoordsXtend(t *testing.T) {
	// An Xtend project always has something to sync — the two
	// runtime libraries the generated code may need — even with an
	// empty `dependencies:` list, so it never takes the skip path.
	cfg := config.NewDefaultConfig()
	cfg.Xtend = true
	compile, provided := projectSyncCoords(cfg)
	if !slices.Equal(compile, services.XtendRuntimeLibCoords()) {
		t.Fatalf("compile = %v, want the Xtend runtime libs %v", compile, services.XtendRuntimeLibCoords())
	}
	if len(provided) != 0 {
		t.Fatalf("provided = %v, want empty", provided)
	}
}

func TestGradleResolverArgs(t *testing.T) {
	args := gradleResolverArgs("/tools/gradle-launcher.jar", "/tmp/resolver", "/home/u/.aixfy-gradle", false, "2g", "/home/u/temp/gradle", false)
	if slices.Contains(args, "-q") {
		t.Fatalf("args %v contain -q, which suppresses the download lines the live stream shows", args)
	}
	for _, want := range []string{
		"printDependencyPaths",
		"printDependencyGraph",
		"--parallel",
		"--no-problems-report",
		"-jar", "/tools/gradle-launcher.jar",
		"-p", "/tmp/resolver",
		"--gradle-user-home", "/home/u/.aixfy-gradle",
	} {
		if !slices.Contains(args, want) {
			t.Fatalf("args %v miss %q", args, want)
		}
	}
	// --console=plain is NOT passed: the launcher jar rejects any
	// flag outside its small known set (it fails loudly on unknown
	// flags), so passing it breaks every Gradle sync.
	if slices.Contains(args, "--console=plain") {
		t.Fatalf("args %v contain --console=plain, which the Gradle launcher jar rejects", args)
	}
	// No Gradle user home configured: no flag at all, not an empty one.
	if args := gradleResolverArgs("/tools/gradle-launcher.jar", "/tmp/resolver", "", false, "2g", "", false); slices.Contains(args, "--gradle-user-home") {
		t.Fatalf("args %v pass --gradle-user-home with no home configured", args)
	}
	// Desktop argv is exactly the pre-embedded argv: no
	// --embedded, no heap, no native-off property leaks in.
	wantDesktop := []string{
		"-Djava.net.preferIPv4Stack=true",
		"-Djava.io.tmpdir=/home/u/temp/gradle",
		"-jar", "/tools/gradle-launcher.jar",
		"-p", "/tmp/resolver",
		"printDependencyPaths",
		"printDependencyGraph",
		"--parallel",
		"--no-problems-report",
		"--gradle-user-home", "/home/u/.aixfy-gradle",
	}
	if !slices.Equal(args, wantDesktop) {
		t.Fatalf("desktop args = %v, want exactly %v", args, wantDesktop)
	}
}

// Embedded (Android/app) argv: Gradle runs in the launcher JVM,
// so the launcher gets --embedded, its heap on its own command
// line, and native services off (glibc .so files Android refuses).
// The task names and streaming flags stay identical to desktop.
func TestGradleResolverArgsEmbedded(t *testing.T) {
	args := gradleResolverArgs("/tools/gradle-launcher.jar", "/tmp/resolver", "/home/u/.aixfy-gradle", true, "512m", "/home/u/temp/gradle", false)
	want := []string{
		"-Djava.net.preferIPv4Stack=true",
		"-Djava.io.tmpdir=/home/u/temp/gradle",
		"-Dorg.gradle.native=false",
		"-Xmx512m",
		"-jar", "/tools/gradle-launcher.jar",
		"-p", "/tmp/resolver",
		"printDependencyPaths",
		"printDependencyGraph",
		"--parallel",
		"--no-problems-report",
		"--embedded",
		"--gradle-user-home", "/home/u/.aixfy-gradle",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("embedded args = %v, want exactly %v", args, want)
	}
}
