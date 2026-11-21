package commands

// runSyncThenBuild is the whole behaviour of `aixfy sync build`: run
// sync first, and only run build when sync succeeded. It returns the
// first non-zero exit code, so a failed sync skips the build entirely
// and a failed build is still reported as a failure. The two steps
// are passed in as functions so the ordering and short-circuiting
// can be tested without a project, a JDK or the network — the live
// command just passes DepsCommand.RunSync and BuildCommand.Run.
func runSyncThenBuild(sync func() int, build func() int) int {
	if code := sync(); code != 0 {
		return code
	}
	return build()
}
