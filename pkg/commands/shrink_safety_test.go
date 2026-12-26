package commands

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSafetyTestJar(t *testing.T, entries map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.jar")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range entries {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestShrinkSafetyRulesShapes(t *testing.T) {
	jar := writeSafetyTestJar(t, map[string]string{
		"com/example/Main.class":                           "x",
		"com/google/gson/annotations/SerializedName.class": "x",
		"com/google/gson/Gson.class":                       "x",
		"META-INF/services/com.example.Plugin":             "# comment\ncom.example.PluginImpl\n\n",
	})
	rules := strings.Join(shrinkSafetyRules(jar), "\n")
	for _, want := range []string{
		"native <methods>;",
		"java.io.Serializable",
		"Parcelable$Creator CREATOR",
		"android.view.View",
		"JavascriptInterface",
		"@com.google.gson.annotations.SerializedName <fields>;",
		"-keepattributes Signature, InnerClasses, EnclosingMethod",
		"-keep class com.example.PluginImpl { *; }",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("safety rules missing %q", want)
		}
	}
}

func TestShrinkSafetyRulesNoReflectionLibNoAttributes(t *testing.T) {
	jar := writeSafetyTestJar(t, map[string]string{"com/example/Main.class": "x"})
	rules := strings.Join(shrinkSafetyRules(jar), "\n")
	if strings.Contains(rules, "-keepattributes Signature") {
		t.Error("attribute keeps must stay gated on reflection libraries")
	}
}

func TestJarConsumerRules(t *testing.T) {
	jar := writeSafetyTestJar(t, map[string]string{
		"com/example/Main.class":      "x",
		"META-INF/proguard/gson.pro":  "-keep class com.example.Kept { *; }\n",
		"META-INF/proguard/notes.txt": "not rules",
		"META-INF/MANIFEST.MF":        "Manifest-Version: 1.0\n",
	})
	texts, err := jarConsumerRules(jar)
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != 1 || !strings.Contains(texts[0], "com.example.Kept") {
		t.Fatalf("consumer rules = %v", texts)
	}
}

func TestVerifyShrunkJar(t *testing.T) {
	pre := map[string]bool{"com/example/Kept": true, "com/example/Gone": true}
	rules := []string{
		"-keep class com.example.Kept { *; }",
		"-keep class com.example.Gone { *; }",
		"-keep class com.example.Wild* { *; }",
		"-keepnames class com.example.Gone { *; }",
	}
	post := writeSafetyTestJar(t, map[string]string{"com/example/Kept.class": "x"})
	err := verifyShrunkJar(pre, post, rules)
	if err == nil || !strings.Contains(err.Error(), "com.example.Gone") {
		t.Fatalf("expected missing-class error naming Gone, got %v", err)
	}
	postOK := writeSafetyTestJar(t, map[string]string{
		"com/example/Kept.class": "x",
		"com/example/Gone.class": "x",
	})
	if err := verifyShrunkJar(pre, postOK, rules); err != nil {
		t.Fatalf("complete jar must verify: %v", err)
	}
}

func TestServiceProvidersMerge(t *testing.T) {
	bc := &BuildCommand{}
	bc.collectServiceEntry("META-INF/services/com.example.Plugin",
		[]byte("com.example.One\n# note\ncom.example.Two\n"))
	bc.collectServiceEntry("META-INF/services/com.example.Plugin",
		[]byte("com.example.Two\ncom.example.Three\n"))
	got := bc.serviceProviders["META-INF/services/com.example.Plugin"]
	want := []string{"com.example.One", "com.example.Two", "com.example.Three"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("providers = %v, want %v", got, want)
	}
}
