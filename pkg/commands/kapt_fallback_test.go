package commands

import "testing"

// resolveKotlinLanguageVersion (P2-3): the KaptCli fallback must
// apply the same kotlin_version pin logic AixfyC applies
// programmatically (KotlinCompiler.kt) — empty pin means engine
// default, a 2.x pin yields its major.minor, a pin newer than the
// engine clamps to the engine version, a 1.x pin fails loudly.
func TestResolveKotlinLanguageVersion(t *testing.T) {
	const engine = "2.4.21"
	cases := []struct {
		pin     string
		want    string
		clamped bool
		wantErr bool
	}{
		{"", "", false, false},
		{"2.4.21", "2.4", false, false},
		{"2.0.0", "2.0", false, false},
		{"2.1.20", "2.1", false, false},
		{"2.5.0", "2.4", true, false},
		{"2.4.30", "2.4", true, false},
		{"3.0.0", "2.4", true, false},
		{"'2.0.0'", "2.0", false, false},
		{"2.4.21-RC", "2.4", false, false},
		{"1.9.24", "", false, true},
		{"1.8.0", "", false, true},
		{"abc", "", false, true},
		{"2", "", false, true},
	}
	for _, c := range cases {
		got, clamped, err := resolveKotlinLanguageVersion(c.pin, engine)
		if c.wantErr {
			if err == nil {
				t.Errorf("resolveKotlinLanguageVersion(%q) = %q, want error", c.pin, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("resolveKotlinLanguageVersion(%q) errored: %v", c.pin, err)
			continue
		}
		if got != c.want || clamped != c.clamped {
			t.Errorf("resolveKotlinLanguageVersion(%q) = (%q, clamped=%v), want (%q, clamped=%v)", c.pin, got, clamped, c.want, c.clamped)
		}
	}
}

// encodeKaptJavacArgs (P2-3): the bytes must be exactly what
// Java's ObjectOutputStream produces for the same pairs — the
// expected values below are the real JDK 17 output for
// writeInt(2) + writeUTF("-source") + writeUTF(v) +
// writeUTF("-target") + writeUTF(v), Base64-encoded. If this
// test goes red, kapt will misread the stub compile level.
func TestEncodeKaptJavacArgs(t *testing.T) {
	cases := []struct {
		pairs [][2]string
		want  string
	}{
		{
			[][2]string{{"-source", "8"}, {"-target", "8"}},
			"rO0ABXccAAAAAgAHLXNvdXJjZQABOAAHLXRhcmdldAABOA==",
		},
		{
			[][2]string{{"-source", "17"}, {"-target", "17"}},
			"rO0ABXceAAAAAgAHLXNvdXJjZQACMTcABy10YXJnZXQAAjE3",
		},
	}
	for _, c := range cases {
		if got := encodeKaptJavacArgs(c.pairs); got != c.want {
			t.Errorf("encodeKaptJavacArgs(%v) = %q, want %q", c.pairs, got, c.want)
		}
	}
}
