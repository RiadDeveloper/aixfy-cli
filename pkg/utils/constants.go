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
	// MIT nb208 runtime, rebuilt from appinventor-sources @ bff9f43
	// (ant AndroidRuntime -Dlang.version=8 + ant BuildServer):
	// YaVersion 240, BLOCKS_LANGUAGE_VERSION 41. The 239→240
	// change is only the blocks-language bump; the runtime classes
	// are otherwise the same 1161 classes (GeoJSONUtil lost the
	// parseColorOrNull helper, Barcode gained 3 anonymous classes,
	// webrtc is a newer upstream version: 396 classes vs 297).
	Ai2RuntimeVersion    = "240"
	Ai2AnnotationVersion = "1.0.0"

	// Fallback platform SDK version, used only when the install ships
	// no bundled android.jar at all (so there is no level to derive).
	// The build otherwise compiles against the highest bundled level
	// (see LibService.bundledDefaultLevel) — today that is API 36.
	AndroidPlatformSdkVersion = "36"
)
