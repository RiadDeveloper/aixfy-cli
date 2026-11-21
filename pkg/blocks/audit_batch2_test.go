package blocks

import "testing"

func TestAuditSanitizeDesignerColorHex(t *testing.T) {
	cases := []struct{ in, want string }{
		{"0xFF112233", "112233"}, // 8-digit with alpha: documented form
		{"0x112233", "112233"},   // 6-digit with 0x: BUG -> "000000"
		{"&H112233", "112233"},   // 6-digit with &H: BUG -> "000000"
		{"&HFF112233", "112233"}, // 8-digit with &H: alpha dropped
		{"112233", "112233"},     // bare 6-digit
		{"#112233", "112233"},    // #-prefixed 6-digit
		{"#FF112233", "112233"},  // #-prefixed 8-digit: alpha dropped
		{"FF112233", "112233"},   // bare 8-digit: alpha should be dropped, not kept
	}
	for _, c := range cases {
		if got := sanitizeDesignerColorHex(c.in); got != c.want {
			t.Errorf("BUG: sanitizeDesignerColorHex(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestAuditNormalizeBlockColorHex(t *testing.T) {
	cases := []struct{ in, want string }{
		{"0x112233", "#112233"},   // 6-digit 0x: was passed raw ("0x112233") -> invalid SVG fill
		{"&H112233", "#112233"},   // 6-digit &H: old val[4:] gave "#5566"
		{"0xFF112233", "#112233"}, // 8-digit 0x: alpha dropped
		{"&HFF112233", "#112233"}, // 8-digit &H: alpha dropped
		{"#112233", "#112233"},
		{"FF112233", "#112233"},
		{"112233", "#112233"},
		{"white", "white"}, // named colours pass through unchanged
		{"", ""},
	}
	for _, c := range cases {
		if got := normalizeBlockColorHex(c.in); got != c.want {
			t.Errorf("normalizeBlockColorHex(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
