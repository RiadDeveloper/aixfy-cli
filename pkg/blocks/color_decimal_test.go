package blocks

import "testing"

func TestDecimalColorDefault(t *testing.T) {
	cases := map[string]string{
		"-16777216": "#000000",
		"-1":        "#FFFFFF",
		"-65536":    "#FF0000",
		"white":     "white",
		"#FF0000":   "#FF0000",
		"FF0000":    "#FF0000",
	}
	for in, want := range cases {
		if got := normalizeBlockColorHex(in); got != want {
			t.Errorf("normalizeBlockColorHex(%q) = %q, want %q", in, got, want)
		}
	}
	if got := sanitizeDesignerColorHex("-16711936"); got != "00FF00" {
		t.Errorf("sanitizeDesignerColorHex decimal = %q, want 00FF00", got)
	}
	if got := sanitizeDesignerColorHex("112233"); got != "112233" {
		t.Errorf("sanitizeDesignerColorHex hex = %q, want 112233", got)
	}
}
