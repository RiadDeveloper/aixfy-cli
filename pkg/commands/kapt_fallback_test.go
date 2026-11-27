package commands

import (
	"encoding/base64"
	"strings"
	"testing"
)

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

// TestEncodeKaptJavacArgsLargeBody (A-P2-13): past 255 body bytes
// the encoder must switch to TC_BLOCKDATALONG (0x7A) with an 8-byte
// length — the 1-byte TC_BLOCKDATA length used to truncate silently
// (byte(300) == 44) and corrupt the stream. The check is
// structural, per the Java Object Serialization Specification:
// stream header, block-data tag, declared length, body.
func TestEncodeKaptJavacArgsLargeBody(t *testing.T) {
	decode := func(t *testing.T, enc string) []byte {
		t.Helper()
		raw, err := base64.StdEncoding.DecodeString(enc)
		if err != nil {
			t.Fatalf("base64 decode: %v", err)
		}
		return raw
	}
	// One pair {"-source", V}: body = 4 (count) + (2+7) + (2+len(V)).
	// len(V) = 240 -> body 255 (BLOCKDATA); len(V) = 241 -> body 256
	// (BLOCKDATALONG); len(V) = 300 -> body 315 (BLOCKDATALONG).
	for _, tc := range []struct {
		valueLen int
		wantTag  byte
		wantBody int
	}{
		{240, 0x77, 255},
		{241, 0x7A, 256},
		{300, 0x7A, 315},
	} {
		raw := decode(t, encodeKaptJavacArgs([][2]string{{"-source", strings.Repeat("x", tc.valueLen)}}))
		if len(raw) < 5 || raw[0] != 0xAC || raw[1] != 0xED || raw[2] != 0x00 || raw[3] != 0x05 {
			t.Fatalf("value len %d: bad stream header %x", tc.valueLen, raw[:4])
		}
		if raw[4] != tc.wantTag {
			t.Fatalf("value len %d (body %d): tag 0x%02x, want 0x%02x", tc.valueLen, tc.wantBody, raw[4], tc.wantTag)
		}
		var declared, bodyOff int
		if tc.wantTag == 0x77 {
			declared = int(raw[5])
			bodyOff = 6
		} else {
			for i := 0; i < 8; i++ {
				declared = declared<<8 | int(raw[5+i])
			}
			bodyOff = 13
		}
		if declared != tc.wantBody {
			t.Fatalf("value len %d: declared length %d, want %d", tc.valueLen, declared, tc.wantBody)
		}
		if len(raw)-bodyOff != tc.wantBody {
			t.Fatalf("value len %d: %d body bytes follow the header, want %d (truncated?)", tc.valueLen, len(raw)-bodyOff, tc.wantBody)
		}
		// The body itself: int count 1, then writeUTF("-source"),
		// then writeUTF(<valueLen> x's).
		body := raw[bodyOff:]
		if body[0] != 0 || body[1] != 0 || body[2] != 0 || body[3] != 1 {
			t.Fatalf("value len %d: body count bytes %x, want 00 00 00 01", tc.valueLen, body[:4])
		}
		if !strings.Contains(string(body), "-source") || !strings.Contains(string(body), strings.Repeat("x", tc.valueLen)) {
			t.Fatalf("value len %d: body does not contain the pair", tc.valueLen)
		}
	}
}
