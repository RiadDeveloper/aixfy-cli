package utils

const (
	PackageVersion  = "1.0.0"
	BuiltWithString = "AIXFY CLI (https://github.com/RiadDeveloper/aixfy-cli-go)"

	ProvidedDepsBoxName         = "ai2-provided-deps"
	BuildLibsBoxName            = "build-libs"
	ExtensionDepsBoxName        = "deps"
	TimestampBoxName            = "timestamps"
	ConfigTimestampKey          = "AIXFY-yaml"
	AndroidManifestTimestampKey = "android-manifest-xml"

	DefaultKtVersion = "2.4.21"

	AnnotationProcVersion = "1.0.0"
	// MIT nb207 runtime, rebuilt from appinventor-sources @ 006ad27d
	// (ant AndroidRuntime -Dlang.version=8): YaVersion 239,
	// BLOCKS_LANGUAGE_VERSION 40. The old pin "nb190b.1" was already
	// stale versus the bundled jar it named, whose YaVersion was 233.
	Ai2RuntimeVersion    = "239"
	Ai2AnnotationVersion = "1.0.0"

	// Fallback platform SDK version, used only when the install ships
	// no bundled android.jar at all (so there is no level to derive).
	// The build otherwise compiles against the highest bundled level
	// (see LibService.bundledDefaultLevel) — today that is API 36.
	AndroidPlatformSdkVersion = "36"
)
