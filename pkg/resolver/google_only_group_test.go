package resolver

import "testing"

func TestGoogleOnlyGroup(t *testing.T) {
	for _, g := range []string{"androidx.core", "com.google.android.gms", "com.google.android.ump", "com.google.firebase", "com.android.tools"} {
		if !googleOnlyGroup(g) {
			t.Fatalf("%s must be google-only", g)
		}
	}
	for _, g := range []string{"com.google.code.gson", "org.jetbrains.kotlin", "com.squareup.okhttp3", "io.grpc"} {
		if googleOnlyGroup(g) {
			t.Fatalf("%s must not be google-only", g)
		}
	}
	central := NewRemoteRepository("https://repo1.maven.org/maven2", "default", nil)
	google := NewRemoteRepository("https://dl.google.com/dl/android/maven2", "default", nil)
	custom := NewRemoteRepository("https://example.com/maven2", "custom", nil)
	if !skipRepoForGroup(central, "androidx.core") {
		t.Fatal("central must be skipped for androidx")
	}
	if skipRepoForGroup(google, "androidx.core") || skipRepoForGroup(custom, "androidx.core") {
		t.Fatal("google/custom repos must never be skipped")
	}
	if skipRepoForGroup(central, "com.google.code.gson") {
		t.Fatal("central must not be skipped for gson")
	}
}
