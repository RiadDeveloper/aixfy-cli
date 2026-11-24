package commands

import (
	"errors"
	"fmt"
	"sync"

	"aixfy/pkg/jarsecurity"
	"aixfy/pkg/services"
)

// verifyOwnJarFile is the commands-side form of
// LibService.verifyOwnJar, for own jars resolved directly through
// the FileService instead of a LibService resolver (the Gradle
// launcher in deps.go, the desugar jar in deannotateSources).
// Same policy: a hash mismatch or a bad manifest signature fails
// loudly; the no-manifest cases only warn once per process.
func verifyOwnJarFile(fs *services.FileService, lgr *services.Logger, path string) error {
	root, ok := fs.ResolveLibPath()
	if !ok {
		warnJarVerificationOnce(lgr, "no-install-root", "jar security: cannot resolve the install root — skipping manifest verification")
		return nil
	}
	err := jarsecurity.VerifyJar(root, path)
	if err == nil {
		return nil
	}
	if errors.Is(err, jarsecurity.ErrNoManifest) || errors.Is(err, jarsecurity.ErrNoManifestSignature) || errors.Is(err, jarsecurity.ErrNoManifestEntry) {
		warnJarVerificationOnce(lgr, cmdErrKind(err), fmt.Sprintf("jar security: %v — proceeding without full manifest verification for %s", err, path))
		return nil
	}
	return err
}

// cmdErrKind maps a sentinel VerifyJar error to a stable dedup key
// for the once-per-process warning (services-side twin: errKind).
func cmdErrKind(err error) string {
	switch {
	case errors.Is(err, jarsecurity.ErrNoManifest):
		return "no-manifest"
	case errors.Is(err, jarsecurity.ErrNoManifestSignature):
		return "no-manifest-signature"
	case errors.Is(err, jarsecurity.ErrNoManifestEntry):
		return "no-manifest-entry"
	default:
		return "other"
	}
}

var (
	cmdJarWarnMu sync.Mutex
	cmdJarWarned = map[string]bool{}
)

// warnJarVerificationOnce logs a jar-security warning at most once
// per process per key: a build resolves the same jars many times,
// and repeating the warning on every call would spam the log.
// A nil logger warns silently (unit-test helpers).
func warnJarVerificationOnce(lgr *services.Logger, key, msg string) {
	cmdJarWarnMu.Lock()
	defer cmdJarWarnMu.Unlock()
	if cmdJarWarned[key] {
		return
	}
	cmdJarWarned[key] = true
	if lgr != nil {
		lgr.Warn(msg)
	}
}
