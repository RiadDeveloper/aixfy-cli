package blocks

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/golang/freetype/truetype"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
)

var designerColorHexRe = regexp.MustCompile(`^[0-9a-fA-F]{6}([0-9a-fA-F]{2})?$`)

// sanitizeDesignerColorHex reduces a free-form @DesignerProperty
// colour default to a validated hex string (no '#'), or "000000"
// when it is not a colour at all. MIT colour defaults are usually
// "0xAARRGGBB" / "&HAARRGGBB" (the leading alpha pair is dropped —
// the Designer swatches are opaque) or a bare RRGGBB; a 6-digit
// "0xRRGGBB" / "&HRRGGBB" has no alpha pair, so only the 2-char
// prefix is stripped and the 6 digits are kept. Anything else
// (a decimal integer, a colour name, a quote) used to be interpolated
// raw into fill attributes, breaking the SVG and failing the whole
// docs step, so it falls back to black instead.
func sanitizeDesignerColorHex(defaultValue string) string {
	s := strings.TrimSpace(defaultValue)
	if len(s) > 2 && (strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "&H")) {
		s = s[2:]
	}
	s = strings.TrimPrefix(s, "#")
	if !designerColorHexRe.MatchString(s) {
		// Decimal ARGB integer, MIT's usual colour default form
		// ("-16777216" black, "-1" white). Hex wins first above,
		// so a bare 6/8-digit hex default keeps its meaning.
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return fmt.Sprintf("%06X", uint32(n)&0xFFFFFF)
		}
		return "000000"
	}
	if len(s) == 8 {
		s = s[2:]
	}
	return s
}

// normalizeBlockColorHex turns a free-form colour default into a
// "#RRGGBB" SVG fill when it is written as a hex colour (a 0x/&H/#
// prefix or bare 6/8 hex digits, with an optional alpha pair that is
// dropped — same rule as sanitizeDesignerColorHex) or as a decimal
// ARGB integer, the form MIT colour defaults usually take
// ("-16777216" is opaque black, "-1" is opaque white). A raw
// decimal is not a valid SVG fill, so passing it through broke
// block-image generation for every colour property with a decimal
// default. Anything else (e.g. "white") is returned unchanged, so
// named colours keep working as SVG fills.
func normalizeBlockColorHex(val string) string {
	s := strings.TrimSpace(val)
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "&H") || strings.HasPrefix(s, "#") || designerColorHexRe.MatchString(s) {
		return "#" + sanitizeDesignerColorHex(s)
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return fmt.Sprintf("#%06X", uint32(n)&0xFFFFFF)
	}
	return val
}

// gradientColors splits a gradient default ("#FF0000,#0000FF", or
// two decimal ARGB values) into its start and end "#RRGGBB"
// colours. A single colour fades to itself; an empty default is
// black to white, so the docs image always shows a real gradient.
func gradientColors(defaultValue string) (string, string) {
	parts := strings.FieldsFunc(defaultValue, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t'
	})
	if len(parts) == 0 {
		return "#000000", "#FFFFFF"
	}
	start := normalizeBlockColorHex(parts[0])
	if len(parts) == 1 {
		return start, start
	}
	return start, normalizeBlockColorHex(parts[len(parts)-1])
}

// looksLikeHexColor reports whether a default value is written as a
// hex colour ("#RRGGBB" or "#AARRGGBB"). A text default that merely
// starts with "#" (e.g. "#hashtag") is not a colour — the old
// strings.HasPrefix check drew a colour swatch for it in method and
// setter blocks.
func looksLikeHexColor(defaultValue string) bool {
	s := strings.TrimSpace(defaultValue)
	if !strings.HasPrefix(s, "#") {
		return false
	}
	return designerColorHexRe.MatchString(strings.TrimPrefix(s, "#"))
}

var regularFace font.Face
var measureMu sync.Mutex

// The font is selected once per process and memoised: the
// measuring face (init below) and the rasterizer's parsedTTF must
// be the same font, and FontIdentity must name the font actually
// in memory — a system font file replaced mid-process
// must not make the docs/blocks cache key claim the new
// font while rendering still uses the loaded one.
var (
	fontOnce           sync.Once
	loadedFont         *truetype.Font
	loadedFontIdentity string
)

// FontIdentity names the font block rendering uses in this
// process: the system font file loadFont selected (path + content
// hash), or the embedded GoRegular fallback. The docs/blocks
// cache key includes it — the same components.json renders
// different PNG bytes under Arial than under the fallback.
func FontIdentity() string {
	loadFont()
	return loadedFontIdentity
}

func loadFont() *truetype.Font {
	fontOnce.Do(selectFont)
	return loadedFont
}

func selectFont() {
	paths := []string{
		"C:\\Windows\\Fonts\\arial.ttf",
		"C:\\Windows\\Fonts\\Arial.ttf",
		"/Library/Fonts/Arial.ttf",                                        // macOS (older)
		"/System/Library/Fonts/Supplemental/Arial.ttf",                    // macOS (Catalina+)
		"/usr/share/fonts/truetype/msttcorefonts/Arial.ttf",               // Linux (MSTTCoreFonts capitalized)
		"/usr/share/fonts/truetype/msttcorefonts/arial.ttf",               // Linux (MSTTCoreFonts lowercase)
		"/usr/share/fonts/truetype/liberation/LiberationSans-Regular.ttf", // Linux (Liberation Sans)
		"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",                 // Linux (DejaVu Sans)
		"/usr/share/fonts/truetype/freefont/FreeSans.ttf",                 // Linux (FreeSans)
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err == nil {
			f, err := truetype.Parse(data)
			if err == nil {
				sum := sha256.Sum256(data)
				loadedFont = f
				loadedFontIdentity = "file:" + p + ":" + hex.EncodeToString(sum[:])
				return
			}
		}
	}
	// Fallback to GoRegular
	f, _ := truetype.Parse(goregular.TTF)
	sum := sha256.Sum256(goregular.TTF)
	loadedFont = f
	loadedFontIdentity = "embedded:goregular:" + hex.EncodeToString(sum[:])
}

func init() {
	f := loadFont()
	regularFace = truetype.NewFace(f, &truetype.Options{
		Size: 11,
		DPI:  72,
	})
}

// MeasureTextWidth calculates text width using GoRegular font (matching cV.a in Java)
func MeasureTextWidth(text string) float64 {
	if text == "" {
		return 0
	}
	measureMu.Lock()
	defer measureMu.Unlock()
	drawer := font.Drawer{Face: regularFace}
	width := float64(drawer.MeasureString(text) >> 6)
	return width * 1.35
}

// Helpers from df.java (shadow blocks rendering)

func truncateVal(val string, limit int) string {
	runes := []rune(val)
	if len(runes) <= limit {
		return val
	}
	return string(runes[:limit]) + "..."
}

func drawHelperDropdown(name, defaultValue string, tx, ty, width, labelWidth, valWidth float64, isAsset bool, color, highlightColor string) string {
	name = html.EscapeString(name)
	defaultValue = html.EscapeString(defaultValue)
	path := fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/>`, tx, ty, color, width)
	rect := ""
	if !isAsset {
		rect = fmt.Sprintf(`<rect transform="translate(%f,%f)" fill="%s" x="%f" rx="4" ry="4" y="5" height="16" width="%f"/>`, tx, ty, highlightColor, labelWidth+17.0, valWidth+26.0)
	}
	text := ""
	if !isAsset {
		text = fmt.Sprintf(`<text transform="translate(%f,%f)" fill="white" x="10" y="18" font-family="Arial" font-size="11pt"><tspan>%s</tspan><tspan dx="10" fill="black">%s</tspan><tspan dx="4" fill="%s">▾</tspan></text>`, tx, ty, name, defaultValue, color)
	} else {
		text = fmt.Sprintf(`<text transform="translate(%f,%f)" fill="white" x="10" y="18" font-family="Arial" font-size="11pt"><tspan>%s</tspan></text>`, tx, ty, name)
	}
	return path + rect + text
}

func drawHelperCheckbox(name string, tx, ty, width, labelWidth float64, platform string) string {
	name = html.EscapeString(name)
	color := "#83b84a"
	highlight := "#c9ddb3"
	switch platform {
	case "kodular":
		color = "#419b45"
		highlight = "#AFD2B1"
	case "niotron":
		color = "#51c2b7"
		highlight = "#b5e1dd"
	case "androidbuilder":
		color = "#87be4c"
		highlight = "#cbe1b3"
	}
	return fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><rect transform="translate(%f,%f)" fill="%s" x="5" rx="4" ry="4" y="5" height="16" width="%f"/><text transform="translate(%f,%f)" fill="white" x="10" y="18" font-family="Arial" font-size="11pt"><tspan dx="0" fill="black">%s</tspan><tspan dx="0" fill="%s"> ▾</tspan></text>`,
		tx, ty, color, width, tx, ty, highlight, labelWidth+26.0, tx, ty, name, color)
}

func drawHelperChoices(name string, tx, ty, width, labelWidth float64, platform string) string {
	name = html.EscapeString(name)
	color := "#38855e"
	highlight := "#A8C2B4"
	switch platform {
	case "kodular":
		color = "#47a84c"
		highlight = "#AFD2B1"
	case "niotron":
		color = "#398d5f"
		highlight = "#A8C2B4"
	case "androidbuilder":
		color = "#46a06f"
		highlight = "#AECDBC"
	}
	return fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><rect transform="translate(%f,%f)" fill="%s" x="5" rx="4" ry="4" y="5" height="16" width="%f"/><text transform="translate(%f,%f)" fill="white" x="10" y="18" font-family="Arial" font-size="11pt"><tspan dx="0" fill="black">%s</tspan><tspan dx="0" fill="%s"> ▾</tspan></text>`,
		tx, ty, color, width, tx, ty, highlight, labelWidth+26.0, tx, ty, name, color)
}

func drawHelperNumber(val string, tx, ty, width, valWidth float64, platform string) string {
	val = html.EscapeString(val)
	color := "#3f71b5"
	highlight := "#b2c6e1"
	switch platform {
	case "kodular":
		color = "#3949ab"
		highlight = "#b0b6dd"
	case "niotron":
		color = "#5f27cd"
		highlight = "#bfa9eb"
	case "androidbuilder":
		color = "#3d5afe"
		highlight = "#b1bdff"
	}
	xPos := 9
	if len(val) > 1 {
		xPos = 8
	}
	return fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><rect transform="translate(%f,%f)" fill="%s" x="5" rx="4" ry="4" y="5" height="16" width="%f"/><text transform="translate(%f,%f)" fill="white" x="%d" y="18" font-family="Arial" font-size="11pt"><tspan dx="5" fill="black">%s</tspan></text>`,
		tx, ty, color, width, tx, ty, highlight, valWidth+20.0, tx, ty, xPos, val)
}

func drawHelperText(val string, tx, ty, width, valWidth float64, platform string) string {
	val = html.EscapeString(val)
	color := "#b32d5e"
	highlight := "#e1abbf"
	switch platform {
	case "kodular", "androidbuilder":
		color = "#d81b60"
		highlight = "#efa4bf"
	case "niotron":
		color = "#ff3052"
		highlight = "#ffacba"
	}
	return fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><rect transform="translate(%f,%f)" fill="%s" x="18" rx="4" ry="4" y="5" height="16" width="%f"/><text transform="translate(%f,%f)" fill="white" x="10" y="18" font-family="Arial" font-size="11pt">"</text><text transform="translate(%f,%f)" fill="black" x="30" y="18" font-family="Arial" font-size="11pt">%s</text><text transform="translate(%f,%f)" fill="white" x="%f" y="18" font-family="Arial" font-size="11pt">"</text>`,
		tx, ty, color, width, tx, ty, highlight, valWidth+25.0, tx, ty, tx, ty, val, tx, ty, valWidth+46.0)
}

func drawHelperList(tx, ty, width float64, platform string) string {
	color := "#49a6d4"
	stroke := "#1d42ee"
	switch platform {
	case "kodular":
		color = "#039be5"
		stroke = "#013ef5"
	case "niotron":
		color = "#34495e"
		stroke = "#0000ff"
	case "androidbuilder":
		color = "#00bbf9"
		stroke = "#004bfd"
	}
	return fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><rect transform="translate(%f,%f)" fill="%s" x="8" rx="5" ry="4" y="4" height="16" width="20" stroke="white" stroke-width="0.5"/><text transform="translate(%f,%f)" fill="white" x="11" y="18" font-family="Arial" font-size="12pt">⚙</text><text transform="translate(%f,%f)" fill="white" x="38" y="18" font-family="Arial" font-size="11pt">create empty list</text>`,
		tx, ty, color, width, tx, ty, stroke, tx, ty, tx, ty)
}

func drawHelperDictionary(tx, ty, width float64, platform string) string {
	color := "#2d1799"
	stroke := "#1209d6"
	switch platform {
	case "kodular":
		color = "#2d1799"
		stroke = "#1209d6"
	case "niotron":
		color = "#2d1799"
		stroke = "#0000ff"
	case "androidbuilder":
		color = "#190e4f"
		stroke = "#0a06b9"
	}
	return fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><rect transform="translate(%f,%f)" fill="%s" x="8" rx="5" ry="4" y="4" height="16" width="20" stroke="white" stroke-width="0.5"/><text transform="translate(%f,%f)" fill="white" x="11" y="18" font-family="Arial" font-size="12pt">⚙</text><text transform="translate(%f,%f)" fill="white" x="38" y="18" font-family="Arial" font-size="11pt">create empty dictionary</text>`,
		tx, ty, color, width, tx, ty, stroke, tx, ty, tx, ty)
}

func drawHelperMakeList(tx, ty float64, items []string, itemType string, platform string) (string, float64) {
	color := "#49a6d4"
	stroke := "#1d42ee"
	switch platform {
	case "kodular":
		color = "#039be5"
		stroke = "#013ef5"
	case "niotron":
		color = "#34495e"
		stroke = "#0000ff"
	case "androidbuilder":
		color = "#00bbf9"
		stroke = "#004bfd"
	}

	count := len(items)
	if count == 0 {
		w := 38.0 + MeasureTextWidth("create empty list") + 15.0
		return drawHelperList(tx, ty, w, platform), w
	}

	listWidth := 140.0
	// Build the main list block path
	path := fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%f`, tx, ty, color, listWidth)
	for i := 0; i < count; i++ {
		path += "v5c0 10-8-8-8 7.5s8-2.5 8 7.5v5"
	}
	path += `H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/>`

	// Draw gear icon and "make a list" text
	gearXML := fmt.Sprintf(`<rect transform="translate(%f,%f)" fill="%s" x="8" rx="5" ry="4" y="4" height="16" width="20" stroke="white" stroke-width="0.5"/>`, tx, ty, stroke)
	gearXML += fmt.Sprintf(`<text transform="translate(%f,%f)" fill="white" x="11" y="18" font-family="Arial" font-size="12pt">⚙</text>`, tx, ty)
	gearXML += fmt.Sprintf(`<text transform="translate(%f,%f)" fill="white" x="38" y="18" font-family="Arial" font-size="11pt">make a list</text>`, tx, ty)

	itemsXML := ""
	maxItemWidth := 0.0

	for i, item := range items {
		item = strings.TrimSpace(item)
		itemY := ty + float64(i)*25.0
		itemX := tx + listWidth

		var itemXML string
		var itemW float64

		switch itemType {
		case "color":
			itemW = 40.0
			itemXML = drawHelperColor(itemX, itemY, itemW, platform, normalizeBlockColorHex(item))
		case "number":
			item = truncateVal(item, 25)
			valW := MeasureTextWidth(item)
			itemW = valW + 25.0
			itemXML = drawHelperNumber(item, itemX, itemY, itemW, valW, platform)
		default:
			// text
			if strings.HasPrefix(item, "\"") && strings.HasSuffix(item, "\"") && len(item) >= 2 {
				item = item[1 : len(item)-1]
			} else if strings.HasPrefix(item, "'") && strings.HasSuffix(item, "'") && len(item) >= 2 {
				item = item[1 : len(item)-1]
			}
			item = truncateVal(item, 25)
			valW := MeasureTextWidth(item)
			itemW = valW + 60.0
			itemXML = drawHelperText(item, itemX, itemY, itemW, valW, platform)
		}

		itemsXML += itemXML
		if itemW > maxItemWidth {
			maxItemWidth = itemW
		}
	}

	return path + gearXML + itemsXML, listWidth + maxItemWidth
}

func drawHelperMakeDictionary(tx, ty float64, pairs []string, platform string) (string, float64) {
	color := "#2d1799"
	stroke := "#1209d6"
	switch platform {
	case "kodular":
		color = "#2d1799"
		stroke = "#1209d6"
	case "niotron":
		color = "#2d1799"
		stroke = "#0000ff"
	case "androidbuilder":
		color = "#190e4f"
		stroke = "#0a06b9"
	}

	count := len(pairs)
	if count == 0 {
		w := 38.0 + MeasureTextWidth("create empty dictionary") + 15.0
		return drawHelperDictionary(tx, ty, w, platform), w
	}

	leftWidth := 38.0 + MeasureTextWidth("make a dictionary") + 15.0
	keyLabelW := MeasureTextWidth("key")
	valLabelW := MeasureTextWidth("value")

	type kvPair struct {
		key        string
		val        string
		keyBlockW  float64
		valBlockW  float64
		pairBlockW float64
		rowW       float64
	}

	parsed := make([]kvPair, count)
	maxRowW := 0.0

	for i, pair := range pairs {
		parts := strings.SplitN(pair, ":", 2)
		k := ""
		v := ""
		if len(parts) > 0 {
			k = strings.TrimSpace(parts[0])
		}
		if len(parts) > 1 {
			v = strings.TrimSpace(parts[1])
		}

		if strings.HasPrefix(k, "\"") && strings.HasSuffix(k, "\"") && len(k) >= 2 {
			k = k[1 : len(k)-1]
		}
		if strings.HasPrefix(v, "\"") && strings.HasSuffix(v, "\"") && len(v) >= 2 {
			v = v[1 : len(v)-1]
		}

		k = truncateVal(k, 25)
		v = truncateVal(v, 25)
		kW := MeasureTextWidth(k) + 60.0
		vW := MeasureTextWidth(v) + 60.0

		// Calculations relative to pair block start
		keyBlockX := 5.0 + keyLabelW + 15.0
		valLabelX := keyBlockX + kW + 10.0
		valBlockX := valLabelX + valLabelW + 15.0

		// The pair block background spans the entire row width to close the value pocket
		pairBlockW := valBlockX + vW + 5.0
		rowW := leftWidth + pairBlockW
		if rowW > maxRowW {
			maxRowW = rowW
		}

		parsed[i] = kvPair{
			key:        k,
			val:        v,
			keyBlockW:  kW,
			valBlockW:  vW,
			pairBlockW: pairBlockW,
			rowW:       rowW,
		}
	}

	// Draw the main left block with sockets
	path := fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%f`, tx, ty, color, leftWidth)
	for i := 0; i < count; i++ {
		path += "v5c0 10-8-8-8 7.5s8-2.5 8 7.5v5"
	}
	path += `H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/>`

	gearXML := fmt.Sprintf(`<rect transform="translate(%f,%f)" fill="%s" x="8" rx="5" ry="4" y="4" height="16" width="20" stroke="white" stroke-width="0.5"/>`, tx, ty, stroke)
	gearXML += fmt.Sprintf(`<text transform="translate(%f,%f)" fill="white" x="11" y="18" font-family="Arial" font-size="12pt">⚙</text>`, tx, ty)
	gearXML += fmt.Sprintf(`<text transform="translate(%f,%f)" fill="white" x="38" y="18" font-family="Arial" font-size="11pt">make a dictionary</text>`, tx, ty)

	elementsXML := ""
	for i, p := range parsed {
		rowY := ty + float64(i)*25.0
		pairX := tx + leftWidth

		// Relative coordinates
		keyLabelX := 5.0
		keyBlockX := keyLabelX + keyLabelW + 15.0
		valLabelX := keyBlockX + p.keyBlockW + 10.0
		valBlockX := valLabelX + valLabelW + 15.0

		// 1. Draw the pair block (solid block with left plug and flat right edge)
		elementsXML += fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/>`,
			pairX, rowY, color, p.pairBlockW)

		// 2. Draw "key" label text
		elementsXML += fmt.Sprintf(`<text fill="white" x="%f" y="%f" font-family="Arial" font-size="11pt">key</text>`,
			pairX+keyLabelX, rowY+17.0)

		// 3. Draw inline socket (pocket) for the key block
		elementsXML += fmt.Sprintf(`<path transform="translate(%f,%f)" fill="#000000" fill-opacity="0.15" stroke="#ffffff" stroke-opacity="0.15" stroke-width="1" d="m0 0h%fv25H0v-5c0-10 8-8 8-7.5s-8-2.5-8-7.5v-5z"/>`,
			pairX+keyBlockX-8.0, rowY, p.keyBlockW+8.0)

		// 4. Draw key text block (flat right edge - since it sits inside the pocket)
		elementsXML += drawHelperText(p.key, pairX+keyBlockX, rowY, p.keyBlockW, p.keyBlockW-60.0, platform)

		// 5. Draw "value" label text
		elementsXML += fmt.Sprintf(`<text fill="white" x="%f" y="%f" font-family="Arial" font-size="11pt">value</text>`,
			pairX+valLabelX, rowY+17.0)

		// 6. Draw inline socket (pocket) for the value block
		elementsXML += fmt.Sprintf(`<path transform="translate(%f,%f)" fill="#000000" fill-opacity="0.15" stroke="#ffffff" stroke-opacity="0.15" stroke-width="1" d="m0 0h%fv25H0v-5c0-10 8-8 8-7.5s-8-2.5-8-7.5v-5z"/>`,
			pairX+valBlockX-8.0, rowY, p.valBlockW+8.0)

		// 7. Draw value text block (flat right edge - since it sits inside the pocket)
		elementsXML += drawHelperText(p.val, pairX+valBlockX, rowY, p.valBlockW, p.valBlockW-60.0, platform)
	}

	return path + gearXML + elementsXML, maxRowW
}

func drawHelperColor(tx, ty, width float64, platform, color string) string {
	// The colour is interpolated into a fill attribute below; escape
	// it like every other interpolated value (a named colour passes
	// through normalizeBlockColorHex unchanged).
	color = html.EscapeString(color)
	bg := "#7d7d7d"
	switch platform {
	case "kodular":
		bg = "#757575"
	case "niotron":
		bg = "#8854d0"
	}
	return fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><rect transform="translate(%f,%f)" fill="%s" x="8" rx="4" ry="4" y="4.5" height="16" width="25"/>`,
		tx, ty, bg, width, tx, ty, color)
}

func drawHelperVariable(name string, tx, ty, width, nameWidth float64, platform string) string {
	name = html.EscapeString(name)
	color := "#d05f2d"
	highlight := "#ecbfab"
	switch platform {
	case "kodular":
		color = "#f4511e"
		highlight = "#fbb9a5"
	case "niotron":
		color = "#e15f41"
		highlight = "#f3bfb3"
	case "androidbuilder":
		color = "#e4572e"
		highlight = "#f4bcab"
	}
	return fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><rect transform="translate(%f,%f)" fill="%s" x="35" rx="4" ry="4" y="4" height="17" width="%f"/><text transform="translate(%f,%f)" fill="white" x="9" y="17" font-family="Arial" font-size="11pt">get</text><text transform="translate(%f,%f)" x="40" y="17" font-family="Arial" font-size="11pt"><tspan fill="black">%s</tspan><tspan dx="3" fill="%s">▾</tspan></text>`,
		tx, ty, color, width, tx, ty, highlight, nameWidth+20.0, tx, ty, tx, ty, name, color)
}

func drawHelperGetter(component, propName string, tx, ty, width, compWidth, propWidth float64, platform string) string {
	component = html.EscapeString(component)
	propName = html.EscapeString(propName)
	color := "#38855e"
	highlight := "#A8C2B4"
	switch platform {
	case "kodular":
		color = "#47a84c"
		highlight = "#AFD2B1"
	case "niotron":
		color = "#398d5f"
		highlight = "#A8C2B4"
	case "androidbuilder":
		color = "#46a06f"
		highlight = "#AECDBC"
	}
	return fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><rect transform="translate(%f,%f)" fill="%s" x="5" rx="4" ry="4" y="4" height="17" width="%f"/><text transform="translate(%f,%f)" x="9" y="17" font-family="Arial" font-size="11pt"><tspan fill="black">%s1</tspan><tspan fill="%s">▾</tspan><tspan fill="white" dx="8">.</tspan></text><rect transform="translate(%f,%f)" fill="%s" x="%f" rx="4" ry="4" y="4" height="17" width="%f"/><text transform="translate(%f,%f)" x="%f" y="17" font-family="Arial" font-size="11pt"><tspan fill="black">%s</tspan><tspan fill="%s">▾</tspan></text>`,
		tx, ty, color, width, tx, ty, highlight, compWidth+30.0, tx, ty, component, color, tx, ty, highlight, compWidth+45.0, propWidth+20.0, tx, ty, compWidth+50.0, propName, color)
}

func drawHelperMethod(component, methodName string, tx, ty, width, compWidth float64, platform string) string {
	component = html.EscapeString(component)
	methodName = html.EscapeString(methodName)
	color := "#986ea1"
	highlight := "#CBBACE"
	switch platform {
	case "kodular":
		color = "#784cd1"
		highlight = "#BFAEE0"
	case "niotron":
		color = "#9981cc"
		highlight = "#C8BFDB"
	case "androidbuilder":
		color = "#ad74ee"
		highlight = "#D1BBEB"
	}
	return fmt.Sprintf(`<path transform="translate(%f,%f)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><text transform="translate(%f,%f)" fill="white" x="10" y="18" font-family="Arial" font-size="11pt">call</text><rect transform="translate(%f,%f)" fill="%s" x="40" rx="4" ry="4" y="4" height="17" width="%f"/><text transform="translate(%f,%f)" x="45" y="17" font-family="Arial" font-size="11pt"><tspan fill="black">%s1</tspan><tspan fill="%s">▾</tspan></text><text transform="translate(%f,%f)" fill="white" x="%f" y="17" font-family="Arial" font-size="11pt">.%s</text>`,
		tx, ty, color, width, tx, ty, tx, ty, highlight, compWidth+30.0, tx, ty, component, color, tx, ty, compWidth+75.0, methodName)
}

// Core SVG templates (replacing db, dc, dd, de, di, dk, dl, dh)

func GenerateEventSVG(platform string, componentName string, event *ComponentEvent) string {
	color := "#B18E35"
	tagColor := "#E0D2AE"
	pillColor := "#DE8F6C"
	switch platform {
	case "kodular":
		color = "#FFA726"
		tagColor = "#FFDCA8"
	case "niotron":
		color = "#FFAD3A"
		tagColor = "#FFDEB0"
	case "androidbuilder":
		color = "#FFA000"
		tagColor = "#FFD999"
	}

	eventName := event.Name
	eventDotName := "." + eventName
	eventLabelWidth := MeasureTextWidth(eventDotName)
	compLabelWidth := MeasureTextWidth(componentName + "1")
	doLabelWidth := MeasureTextWidth("when▾") // static text size reference
	baseWidth := 54.0 + doLabelWidth + compLabelWidth + eventLabelWidth

	paramCount := len(event.Params)
	paramRects := ""
	paramTspans := ""

	if paramCount > 0 {
		firstParam := event.Params[0].Name
		paramWidth := MeasureTextWidth(firstParam)
		paramTspans = fmt.Sprintf(`<tspan fill="black" x="24" dy="25">%s</tspan>`, html.EscapeString(firstParam))
		totalParamWidth := 38.0 + paramWidth + 14.0
		paramRects = fmt.Sprintf(`<rect fill="%s" x="18.0" rx="4" ry="4" y="30" height="16" width="%f"/>`, pillColor, paramWidth+14.0)
		nextX := 18.0 + paramWidth + 26.0

		for i := 1; i < paramCount; i++ {
			p := event.Params[i].Name
			pw := MeasureTextWidth(p)
			paramRects += fmt.Sprintf(`<rect fill="%s" x="%f" rx="4" ry="4" y="30" height="16" width="%f"/>`, pillColor, nextX, pw+14.0)
			nextX += pw + 26.0
			totalParamWidth += pw + 26.0
			paramTspans += fmt.Sprintf(`<tspan fill="black" dx="26">%s</tspan>`, html.EscapeString(p))
		}

		if totalParamWidth >= baseWidth {
			baseWidth = totalParamWidth
		}
	}

	var svg string
	if paramCount > 0 {
		svg = fmt.Sprintf(`<svg width="%f" height="85" xmlns="http://www.w3.org/2000/svg"><path fill="%s" d="m0 8A8 8 0 0 1 8 0H%fv50H66.6l-6 4-3 0-6-4h-7a8 8 0 0 0-8 8v8a8 8 0 0 0 8 8H%fv10H8a8 8 0 0 1-8-8z"/><rect fill="%s" x="54" rx="4" ry="4" y="5" height="16" width="%f"/>`,
			baseWidth, color, baseWidth, baseWidth, tagColor, compLabelWidth+26.0)
		svg += paramRects
		svg += fmt.Sprintf(`<text fill="white" x="9" y="18" font-family="Arial" font-size="11pt"><tspan>when</tspan><tspan fill="black" dx="15">%s1</tspan><tspan dx="4" fill="%s">▾</tspan><tspan dx="9">%s</tspan>`,
			html.EscapeString(componentName), color, html.EscapeString(eventDotName))
		svg += paramTspans
		svg += `<tspan fill="white" x="9" dy="25">do</tspan></text></svg>`
	} else {
		svg = fmt.Sprintf(`<svg width="%f" height="60" xmlns="http://www.w3.org/2000/svg"><path fill="%s" d="m0 8A8 8 0 0 1 8 0H%fv25H66.6l-6 4-3 0-6-4h-7a8 8 0 0 0-8 8v8a8 8 0 0 0 8 8H%fv10H8a8 8 0 0 1-8-8z"/><rect fill="%s" x="54" rx="4" ry="4" y="5" height="16" width="%f"/><text fill="white" x="9" y="18" font-family="Arial" font-size="11pt"><tspan>when</tspan><tspan fill="black" dx="15">%s1</tspan><tspan dx="4" fill="%s">▾</tspan><tspan dx="9">%s</tspan><tspan x="9" dy="25">do</tspan></text></svg>`,
			baseWidth, color, baseWidth, baseWidth, tagColor, compLabelWidth+26.0, html.EscapeString(componentName), color, html.EscapeString(eventDotName))
	}

	return svg
}

func GenerateGetterSVG(platform string, componentName string, prop *ComponentProperty) string {
	color := "#266643"
	tagColor := "#A8C2B4"
	switch platform {
	case "kodular":
		color = "#388E3C"
		tagColor = "#AFD2B1"
	case "niotron":
		color = "#266643"
		tagColor = "#A8C2B4"
	case "androidbuilder":
		color = "#348257"
		tagColor = "#AECDBC"
	}

	propName := prop.Name
	propWidth := MeasureTextWidth(propName)
	compWidth := MeasureTextWidth(componentName + "1")
	baseWidth := compWidth + 61.0 + propWidth + MeasureTextWidth("▾▾.")

	return fmt.Sprintf(`<svg width="%f" height="26" xmlns="http://www.w3.org/2000/svg"><path transform="translate(8,0)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><rect fill="%s" x="13" rx="4" ry="4" y="5" height="16" width="%f"/><rect fill="%s" x="%f" rx="4" ry="4" y="5" height="16" width="%f"/><text fill="black" x="18" y="18" font-family="Arial" font-size="11pt"><tspan>%s1</tspan><tspan dx="4" fill="%s">▾</tspan><tspan fill="white" dx="8">.</tspan><tspan dx="10">%s</tspan><tspan dx="4" fill="%s">▾</tspan></text></svg>`,
		baseWidth, color, baseWidth, tagColor, compWidth+26.0, tagColor, compWidth+53.0, propWidth+26.0, html.EscapeString(componentName), color, html.EscapeString(propName), color)
}

// GenerateMethodSVG renders a method call block. When shadow is on,
// a parameter with no helper and no default value still gets a
// type-based placeholder in its socket (number 0, boolean true,
// color swatch, text "text", list/dictionary empty makers) instead
// of an empty socket; a parameter WITH a default keeps drawing that
// default, exactly as before. When shadow is off, only parameters
// with a default draw anything — the historical behaviour, kept
// byte-identical.
func GenerateMethodSVG(platform string, componentName string, method *ComponentMethod, shadow bool) string {
	color := "#7C5385"
	tagColor := "#CBBACE"
	errorBg := "#BF4343"
	errorHighlight := "#E5B4B4"
	noAssetsMsg := "No available assets"
	switch platform {
	case "kodular":
		color = "#5E35B1"
		tagColor = "#BFAEE0"
		errorBg = "#BF4343"
		errorHighlight = "#E5B4B4"
		noAssetsMsg = "undefined"
	case "niotron":
		color = "#7560A4"
		tagColor = "#C8BFDB"
		errorBg = "#BF4343"
		errorHighlight = "#E5B4B4"
	case "androidbuilder":
		color = "#8B54CC"
		tagColor = "#D1BBEB"
		errorBg = "#FF4500"
		errorHighlight = "#FFB599"
	}

	methodName := method.Name
	methodDotName := "." + methodName
	methodLabelWidth := MeasureTextWidth(methodDotName)
	compLabelWidth := MeasureTextWidth(componentName + "1")
	baseWidth := 65.0 + MeasureTextWidth("call▾") + compLabelWidth + methodLabelWidth
	bodyWidth := baseWidth

	hasReturn := method.ReturnType != ""
	paramCount := len(method.Params)
	tspanOffsetWidth := baseWidth
	if hasReturn {
		tspanOffsetWidth += 8.0
	}

	helpersXML := ""
	maxHelperWidth := 0.0
	currY := 0.0
	maxExtentY := 0.0

	if paramCount > 0 {
		for i := 0; i < paramCount; i++ {
			p := method.Params[i]
			isHelper := p.Helper != nil
			pType := p.Type
			sType := p.ShadowType
			if sType == "" {
				sType = "any"
			}

			currY = float64(25 * (i + 1))
			helperHeight := 25.0

			if isHelper {
				helperText := ""
				isAsset := p.Helper.Type == "ASSET"
				if isAsset {
					helperText = noAssetsMsg
				} else if p.Helper.Data != nil {
					helperText = p.Helper.Data.Tag
				}
				defaultOpt := ""
				if p.Helper.Data != nil {
					defaultOpt = p.Helper.Data.DefaultOpt
				}

				hTextWidth := MeasureTextWidth(helperText)
				defOptWidth := 0.0
				if !isAsset {
					defOptWidth = MeasureTextWidth(defaultOpt)
				}
				arrowWidth := MeasureTextWidth("▾")
				hWidth := hTextWidth + defOptWidth + 25.0
				if !isAsset {
					hWidth = hTextWidth + defOptWidth + arrowWidth + 41.0
				}
				if hWidth > maxHelperWidth {
					maxHelperWidth = hWidth
				}
				helpersXML += drawHelperDropdown(helperText, defaultOpt, tspanOffsetWidth, currY, hWidth, hTextWidth, defOptWidth, isAsset, errorBg, errorHighlight)
			} else if p.DefaultValue != "" || shadow {
				// With shadow blocks
				isColorParam := p.IsColor || looksLikeHexColor(p.DefaultValue) ||
					(shadow && (pType == "color" || sType == "color"))

				if pType == "list" || sType == "list" {
					val := ""
					if p.DefaultValue != "" {
						val = p.DefaultValue
					}
					if val != "" {
						items := strings.Split(val, ",")
						itemType := "text"
						if p.DefaultValueType == "color" {
							itemType = "color"
						} else if p.DefaultValueType == "number" || p.Type == "number" {
							itemType = "number"
						}
						listXML, listW := drawHelperMakeList(tspanOffsetWidth, currY, items, itemType, platform)
						if listW > maxHelperWidth {
							maxHelperWidth = listW
						}
						helpersXML += listXML
						helperHeight = float64(len(items)) * 25.0
					} else {
						hWidth := 38.0 + MeasureTextWidth("create empty list") + 15.0
						if hWidth > maxHelperWidth {
							maxHelperWidth = hWidth
						}
						helpersXML += drawHelperList(tspanOffsetWidth, currY, hWidth, platform)
					}
				} else if pType == "dictionary" || sType == "dictionary" {
					val := ""
					if p.DefaultValue != "" {
						val = p.DefaultValue
					}
					if val != "" {
						pairs := strings.Split(val, ",")
						dictXML, dictW := drawHelperMakeDictionary(tspanOffsetWidth, currY, pairs, platform)
						if dictW > maxHelperWidth {
							maxHelperWidth = dictW
						}
						helpersXML += dictXML
						helperHeight = float64(len(pairs)) * 25.0
					} else {
						hWidth := 38.0 + MeasureTextWidth("create empty dictionary") + 15.0
						if hWidth > maxHelperWidth {
							maxHelperWidth = hWidth
						}
						helpersXML += drawHelperDictionary(tspanOffsetWidth, currY, hWidth, platform)
					}
				} else if pType == "component" || sType == "component" {
					hWidth := MeasureTextWidth("Component") + MeasureTextWidth("Component") + 30.0 + MeasureTextWidth("▾")
					if hWidth > maxHelperWidth {
						maxHelperWidth = hWidth
					}
					helpersXML += drawHelperDropdown("Component", "Component", tspanOffsetWidth, currY, hWidth, MeasureTextWidth("Component"), MeasureTextWidth("Component"), false, color, tagColor)
				} else if pType == "boolean" || sType == "boolean" {
					val := "true"
					if p.DefaultValue != "" {
						val = strings.ToLower(p.DefaultValue)
					}
					val = truncateVal(val, 5)
					hWidth := MeasureTextWidth(val) + 30.0 + MeasureTextWidth("▾")
					if hWidth > maxHelperWidth {
						maxHelperWidth = hWidth
					}
					helpersXML += drawHelperCheckbox(val, tspanOffsetWidth, currY, hWidth, MeasureTextWidth(val), platform)
				} else if isColorParam {
					val := "white"
					if p.DefaultValue != "" {
						val = normalizeBlockColorHex(p.DefaultValue)
					}
					hWidth := 40.0
					if hWidth > maxHelperWidth {
						maxHelperWidth = hWidth
					}
					helpersXML += drawHelperColor(tspanOffsetWidth, currY, hWidth, platform, val)
				} else if pType == "number" || sType == "number" {
					val := "0"
					if p.DefaultValue != "" {
						val = p.DefaultValue
					}
					val = truncateVal(val, 25)
					hWidth := MeasureTextWidth(val) + 30.0
					if hWidth > maxHelperWidth {
						maxHelperWidth = hWidth
					}
					helpersXML += drawHelperNumber(val, tspanOffsetWidth, currY, hWidth, MeasureTextWidth(val), platform)
				} else if pType == "text" || sType == "text" {
					val := ""
					if p.DefaultValue != "" {
						val = p.DefaultValue
					} else if shadow {
						val = "text"
					}
					val = truncateVal(val, 25)
					hWidth := MeasureTextWidth(val) + 60.0
					if hWidth > maxHelperWidth {
						maxHelperWidth = hWidth
					}
					helpersXML += drawHelperText(val, tspanOffsetWidth, currY, hWidth, MeasureTextWidth(val), platform)
				} else if pType == "any" && sType == "variable" {
					val := ""
					if p.DefaultValue != "" {
						val = p.DefaultValue
					}
					val = truncateVal(val, 25)
					hWidth := MeasureTextWidth(val) + 55.0 + MeasureTextWidth("▾")
					if hWidth > maxHelperWidth {
						maxHelperWidth = hWidth
					}
					helpersXML += drawHelperVariable(val, tspanOffsetWidth, currY, hWidth, MeasureTextWidth(val), platform)
				} else if pType == "any" && sType == "getter" {
					val := ""
					if p.DefaultValue != "" {
						val = p.DefaultValue
					}
					val = truncateVal(val, 25)
					hWidth := MeasureTextWidth(componentName) + 55.0 + MeasureTextWidth(val) + MeasureTextWidth("▾")*2
					if hWidth > maxHelperWidth {
						maxHelperWidth = hWidth
					}
					helpersXML += drawHelperGetter(componentName, val, tspanOffsetWidth, currY, hWidth, MeasureTextWidth(componentName), MeasureTextWidth(val), platform)
				} else if pType == "any" && sType == "method" {
					val := ""
					if p.DefaultValue != "" {
						val = p.DefaultValue
					}
					val = truncateVal(val, 25)
					hWidth := MeasureTextWidth(componentName) + 85.0 + MeasureTextWidth(val) + MeasureTextWidth("▾")
					if hWidth > maxHelperWidth {
						maxHelperWidth = hWidth
					}
					helpersXML += drawHelperMethod(componentName, val, tspanOffsetWidth, currY, hWidth, MeasureTextWidth(componentName), platform)
				} else {
					// Fallback to default choices helper if no type matches
					helpersXML += drawHelperChoices("", tspanOffsetWidth, currY, 100.0, 50.0, platform)
				}
			}

			extentY := currY + helperHeight
			if extentY > maxExtentY {
				maxExtentY = extentY
			}
		}
		baseWidth += maxHelperWidth
	}

	standardHeight := 30.0
	if hasReturn {
		if paramCount > 0 {
			standardHeight = float64(26 + paramCount*25)
		} else {
			standardHeight = 26.0
		}
	} else {
		if paramCount > 0 {
			standardHeight = float64(30 + paramCount*25)
		} else {
			standardHeight = 30.0
		}
	}

	svgHeight := standardHeight
	if maxExtentY > svgHeight {
		if hasReturn {
			svgHeight = maxExtentY
		} else {
			svgHeight = maxExtentY + 5.0
		}
	}

	var svg string
	if hasReturn {
		if paramCount > 0 {
			svg = fmt.Sprintf(`<svg width="%f" height="%f" xmlns="http://www.w3.org/2000/svg"><path transform="translate(8,0)" fill="%s" d="m0 0H%fv30c0 10-8-8-8 7.5s8-2.5 8 7.5`,
				baseWidth+8.0, svgHeight, color, bodyWidth)
			for i := 0; i < paramCount-1; i++ {
				svg += "v10c0 10-8-8-8 7.5s8-2.5 8 7.5"
			}
			svg += fmt.Sprintf(`v%fH0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><rect fill="%s" x="50" rx="4" ry="4" y="5" height="16" width="%f"/><text fill="white" x="18" y="18" font-family="Arial" font-size="11pt"><tspan>call</tspan><tspan fill="black" dx="15">%s1</tspan><tspan dx="4" fill="%s">▾</tspan><tspan dx="9">%s</tspan>`,
				svgHeight-(20.0+float64(paramCount)*25.0), tagColor, compLabelWidth+26.0, html.EscapeString(componentName), color, html.EscapeString(methodDotName))

			firstParam := method.Params[0].Name
			paramWidth := MeasureTextWidth(firstParam)
			svg += fmt.Sprintf(`<tspan x="%f" dy="25">%s</tspan>`, bodyWidth-paramWidth-13.0, html.EscapeString(firstParam))
			for i := 1; i < paramCount; i++ {
				p := method.Params[i].Name
				pw := MeasureTextWidth(p)
				svg += fmt.Sprintf(`<tspan x="%f" dy="25">%s</tspan>`, bodyWidth-pw-13.0, html.EscapeString(p))
			}
			svg += "</text>" + helpersXML + "</svg>"
		} else {
			svg = fmt.Sprintf(`<svg width="%f" height="26" xmlns="http://www.w3.org/2000/svg"><path transform="translate(8,0)" fill="%s" d="m0 0H%fv25H0V20c0-10-8 8-8-7.5s8 2.5 8-7.5z"/><rect fill="%s" x="50" rx="4" ry="4" y="5" height="16" width="%f"/><text fill="white" x="18" y="18" font-family="Arial" font-size="11pt"><tspan>call</tspan><tspan fill="black" dx="15">%s1</tspan><tspan dx="4" fill="%s">▾</tspan><tspan dx="9">%s</tspan></text></svg>`,
				baseWidth, color, bodyWidth, tagColor, compLabelWidth+26.0, html.EscapeString(componentName), color, html.EscapeString(methodDotName))
		}
	} else {
		if paramCount > 0 {
			svg = fmt.Sprintf(`<svg width="%f" height="%f" xmlns="http://www.w3.org/2000/svg"><path fill="%s" d="m0 8A8 8 0 0 1 8 0H15l6 4 3 0 6-4H%fv25v5c0 10-8-8-8 7.5s8-2.5 8 7.5`,
				baseWidth, svgHeight, color, bodyWidth)
			for i := 0; i < paramCount-1; i++ {
				svg += "v10c0 10-8-8-8 7.5s8-2.5 8 7.5"
			}
			svg += fmt.Sprintf(`v%fH29.5l-6 4-3 0-6-4H8a8 8 0 0 1-8-8z"/><rect fill="%s" x="42" rx="4" ry="4" y="5" height="16" width="%f"/><text fill="white" x="10" y="18" font-family="Arial" font-size="11pt"><tspan>call</tspan><tspan fill="black" dx="15">%s1</tspan><tspan dx="4" fill="%s">▾</tspan><tspan dx="9">%s</tspan>`,
				svgHeight-(25.0+float64(paramCount)*25.0), tagColor, compLabelWidth+26.0, html.EscapeString(componentName), color, html.EscapeString(methodDotName))

			firstParam := method.Params[0].Name
			paramWidth := MeasureTextWidth(firstParam)
			svg += fmt.Sprintf(`<tspan x="%f" dy="25">%s</tspan>`, bodyWidth-paramWidth-20.0, html.EscapeString(firstParam))
			for i := 1; i < paramCount; i++ {
				p := method.Params[i].Name
				pw := MeasureTextWidth(p)
				svg += fmt.Sprintf(`<tspan x="%f" dy="25">%s</tspan>`, bodyWidth-pw-20.0, html.EscapeString(p))
			}
			svg += "</text>" + helpersXML + "</svg>"
		} else {
			baseWidth -= 8.0
			svg = fmt.Sprintf(`<svg width="%f" height="30" xmlns="http://www.w3.org/2000/svg"><path fill="%s" d="m0 8A8 8 0 0 1 8 0H15l6 4 3 0 6-4H%fv25H29.5l-6 4-3 0-6-4H8a8 8 0 0 1-8-8z"/><rect fill="%s" x="42" rx="4" ry="4" y="5" height="16" width="%f"/><text fill="white" x="10" y="18" font-family="Arial" font-size="11pt"><tspan>call</tspan><tspan fill="black" dx="15">%s1</tspan><tspan dx="4" fill="%s">▾</tspan><tspan dx="9">%s</tspan></text></svg>`,
				baseWidth, color, bodyWidth, tagColor, compLabelWidth+26.0, html.EscapeString(componentName), color, html.EscapeString(methodDotName))
		}
	}

	return svg
}

// GenerateSetterSVG renders a property setter block. The shadow
// flag works like GenerateMethodSVG's: with it on, a property with
// no helper and no default value (from its Designer property or its
// own DefaultValue) still gets a type-based placeholder in its
// socket; with it off, only properties with a default draw one.
func GenerateSetterSVG(platform string, componentName string, prop *ComponentProperty, compProps []ComponentDesignerProperty, shadow bool) string {
	color := "#266643"
	tagColor := "#A8C2B4"
	errorBg := "#BF4343"
	errorHighlight := "#E5B4B4"
	noAssetsMsg := "No available assets"
	switch platform {
	case "kodular":
		color = "#388E3C"
		tagColor = "#AFD2B1"
		errorBg = "#BF4343"
		errorHighlight = "#E5B4B4"
		noAssetsMsg = "undefined"
	case "niotron":
		color = "#266643"
		tagColor = "#A8C2B4"
		errorBg = "#BF4343"
		errorHighlight = "#E5B4B4"
	case "androidbuilder":
		color = "#348257"
		tagColor = "#AECDBC"
		errorBg = "#FF4500"
		errorHighlight = "#FFB599"
	}

	propName := prop.Name
	propWidth := MeasureTextWidth(propName)
	compWidth := MeasureTextWidth(componentName + "1")
	baseWidth := 87.0 + MeasureTextWidth("setto▾▾.") + compWidth + propWidth

	isHelper := prop.Helper != nil
	arrowWidth := MeasureTextWidth("▾")

	helpersXML := ""
	valWidth := 0.0

	// Resolve defaultValue
	defaultValue := ""
	isColor := false
	defaultValueType := ""
	for _, cp := range compProps {
		if cp.Name == propName {
			if cp.EditorType == "color" {
				isColor = true
				if cp.DefaultValue != "" {
					defaultValue = cp.DefaultValue
				}
			} else if cp.DefaultValue != "" {
				defaultValue = cp.DefaultValue
			}
		}
	}
	if defaultValue == "" {
		defaultValue = prop.DefaultValue
	}
	if defaultValueType == "" {
		defaultValueType = prop.DefaultValueType
	}
	if looksLikeHexColor(defaultValue) || prop.IsColor {
		isColor = true
	}

	pType := prop.Type
	sType := prop.ShadowType
	if sType == "" {
		sType = "any"
	}

	if isHelper {
		helperText := ""
		isAsset := prop.Helper.Type == "ASSET"
		if isAsset {
			helperText = noAssetsMsg
		} else if prop.Helper.Data != nil {
			helperText = prop.Helper.Data.Tag
		}
		defaultOpt := ""
		if prop.Helper.Data != nil {
			defaultOpt = prop.Helper.Data.DefaultOpt
		}

		hTextWidth := MeasureTextWidth(helperText)
		defOptWidth := 0.0
		if !isAsset {
			defOptWidth = MeasureTextWidth(defaultOpt)
		}
		valWidth = hTextWidth + defOptWidth + 25.0
		if !isAsset {
			valWidth = hTextWidth + defOptWidth + arrowWidth + 41.0
		}
		helpersXML = drawHelperDropdown(helperText, defaultOpt, baseWidth, 0.0, valWidth, hTextWidth, defOptWidth, isAsset, errorBg, errorHighlight)
	} else if defaultValue != "" || shadow {
		if pType == "list" || sType == "list" {
			if defaultValue != "" {
				items := strings.Split(defaultValue, ",")
				itemType := "text"
				if defaultValueType == "color" {
					itemType = "color"
				} else if defaultValueType == "number" || prop.Type == "number" {
					itemType = "number"
				}
				listXML, listW := drawHelperMakeList(baseWidth, 0.0, items, itemType, platform)
				valWidth = listW
				helpersXML = listXML
			} else {
				valWidth = 38.0 + MeasureTextWidth("create empty list") + 15.0
				helpersXML = drawHelperList(baseWidth, 0.0, valWidth, platform)
			}
		} else if pType == "dictionary" || sType == "dictionary" {
			if defaultValue != "" {
				pairs := strings.Split(defaultValue, ",")
				dictXML, dictW := drawHelperMakeDictionary(baseWidth, 0.0, pairs, platform)
				valWidth = dictW
				helpersXML = dictXML
			} else {
				valWidth = 38.0 + MeasureTextWidth("create empty dictionary") + 15.0
				helpersXML = drawHelperDictionary(baseWidth, 0.0, valWidth, platform)
			}
		} else if pType == "component" || sType == "component" {
			valWidth = MeasureTextWidth("Component") + MeasureTextWidth("Component") + 30.0 + arrowWidth
			helpersXML = drawHelperDropdown("Component", "Component", baseWidth, 0.0, valWidth, MeasureTextWidth("Component"), MeasureTextWidth("Component"), false, color, tagColor)
		} else if pType == "boolean" || sType == "boolean" {
			if defaultValue == "" {
				defaultValue = "true"
			}
			defaultValue = truncateVal(strings.ToLower(defaultValue), 5)
			valWidth = MeasureTextWidth(defaultValue) + 30.0 + arrowWidth
			helpersXML = drawHelperCheckbox(defaultValue, baseWidth, 0.0, valWidth, MeasureTextWidth(defaultValue), platform)
		} else if isColor || prop.IsColor || (shadow && (pType == "color" || sType == "color")) {
			if defaultValue == "" {
				defaultValue = "white"
			} else {
				defaultValue = normalizeBlockColorHex(defaultValue)
			}
			valWidth = 40.0
			helpersXML = drawHelperColor(baseWidth, 0.0, valWidth, platform, defaultValue)
		} else if pType == "number" || sType == "number" {
			if defaultValue == "" {
				defaultValue = "0"
			} else if strings.HasPrefix(defaultValue, "&") && len(defaultValue) > 4 {
				// C-P2-3: the old `"#" + defaultValue[4:]`
				// dropped the first two colour digits of a
				// 6-digit "&HRRGGBB" ("#5566" for "&H112233")
				// — only an 8-digit "&HAARRGGBB" has an alpha
				// pair to drop. Reuse the colour rule from
				// normalizeBlockColorHex instead.
				defaultValue = normalizeBlockColorHex(defaultValue)
			}
			defaultValue = truncateVal(defaultValue, 25)
			valWidth = MeasureTextWidth(defaultValue) + 30.0
			helpersXML = drawHelperNumber(defaultValue, baseWidth, 0.0, valWidth, MeasureTextWidth(defaultValue), platform)
		} else if pType == "text" || sType == "text" {
			if shadow && defaultValue == "" {
				defaultValue = "text"
			}
			defaultValue = truncateVal(defaultValue, 25)
			valWidth = MeasureTextWidth(defaultValue) + 60.0
			helpersXML = drawHelperText(defaultValue, baseWidth, 0.0, valWidth, MeasureTextWidth(defaultValue), platform)
		} else if pType == "any" && sType == "variable" {
			defaultValue = truncateVal(defaultValue, 25)
			valWidth = MeasureTextWidth(defaultValue) + 55.0 + arrowWidth
			helpersXML = drawHelperVariable(defaultValue, baseWidth, 0.0, valWidth, MeasureTextWidth(defaultValue), platform)
		} else if pType == "any" && sType == "getter" {
			defaultValue = truncateVal(defaultValue, 25)
			valWidth = MeasureTextWidth(componentName) + 55.0 + MeasureTextWidth(defaultValue) + arrowWidth*2
			helpersXML = drawHelperGetter(componentName, defaultValue, baseWidth, 0.0, valWidth, MeasureTextWidth(componentName), MeasureTextWidth(defaultValue), platform)
		} else if pType == "any" && sType == "method" {
			defaultValue = truncateVal(defaultValue, 25)
			valWidth = MeasureTextWidth(componentName) + 85.0 + MeasureTextWidth(defaultValue) + arrowWidth
			helpersXML = drawHelperMethod(componentName, defaultValue, baseWidth, 0.0, valWidth, MeasureTextWidth(componentName), platform)
		} else {
			// Fallback to default choices helper if no type matches
			// (mirrors GenerateMethodSVG): a shadow-on setter of an
			// unrecognised type must not render an empty socket.
			valWidth = 100.0
			helpersXML = drawHelperChoices("", baseWidth, 0.0, 100.0, 50.0, platform)
		}
	}

	height := 30.0
	if defaultValue != "" {
		if (pType == "list" || sType == "list") && defaultValue != "" {
			items := strings.Split(defaultValue, ",")
			if len(items)*25 > 30 {
				height = float64(len(items)*25) + 5.0
			}
		} else if (pType == "dictionary" || sType == "dictionary") && defaultValue != "" {
			pairs := strings.Split(defaultValue, ",")
			if len(pairs)*25 > 30 {
				height = float64(len(pairs)*25) + 5.0
			}
		}
	}

	totalWidth := baseWidth + valWidth
	svg := fmt.Sprintf(`<svg width="%f" height="%f" xmlns="http://www.w3.org/2000/svg"><path fill="%s" d="m0 8A8 8 0 0 1 8 0H15l6 4 3 0 6-4H%fv5c0 10-8-8-8 7.5s8-2.5 8 7.5v%fH29.5l-6 4-3 0-6-4H8a8 8 0 0 1-8-8z"/><rect fill="%s" x="39" rx="4" ry="4" y="5" height="16" width="%f"/><rect fill="%s" x="%f" rx="4" ry="4" y="5" height="16" width="%f"/><text fill="white" x="10" y="18" font-family="Arial" font-size="11pt"><tspan>set</tspan><tspan fill="black" dx="15">%s1</tspan><tspan dx="4" fill="%s">▾</tspan><tspan dx="8">.</tspan><tspan dx="10" fill="black">%s</tspan><tspan dx="4" fill="%s">▾</tspan><tspan dx="14">to</tspan></text>`,
		totalWidth, height, color, baseWidth, height-25.0, tagColor, compWidth+26.0, tagColor, compWidth+79.0, propWidth+26.0, html.EscapeString(componentName), color, html.EscapeString(propName), color)
	svg += helpersXML + "</svg>"

	return svg
}

func GenerateDesignerSVG(platform string, prop *ComponentDesignerProperty) string {
	// Unknown platforms fall back to the appinventor colours, like
	// the other generators (which initialise appinventor colours and
	// only override them for known platforms): without this the
	// switch below matches nothing and the function returns "".
	switch platform {
	case "appinventor", "kodular", "niotron", "androidbuilder":
	default:
		platform = "appinventor"
	}

	name := prop.Name
	editorType := prop.EditorType
	defaultValue := prop.DefaultValue

	nameWidth := int(15.0 + MeasureTextWidth(name))
	// The property name is interpolated into the SVG text below;
	// escape it once here (widths keep measuring the raw name).
	escName := html.EscapeString(name)

	var svg string
	switch platform {
	case "appinventor":
		if editorType == "gradient" {
			start, end := gradientColors(defaultValue)
			svg = fmt.Sprintf(`<svg fill="none" height="50" stroke="none" width="275" xmlns="http://www.w3.org/2000/svg"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="0"><stop offset="0" stop-color="%s"/><stop offset="1" stop-color="%s"/></linearGradient></defs><rect fill="#f8f9f3" height="50" width="275" x="0" y="0"/> <text fill="#555555" font-family="Arial" font-size="14" x="5" y="18">%s</text><circle cx="%d" cy="8" fill="#ffffff" r="6" stroke="#bbbbb9" stroke-width="1"/><text fill="#808080" font-family="Arial" font-size="9" x="%f" y="12">?</text><rect x="5" y="26" width="120" height="18" rx="4" fill="url(#g)" stroke="#000000" stroke-width="1"/><text fill="#555555" font-family="Arial" font-size="12" x="132" y="39">%s → %s</text></svg>`,
				html.EscapeString(start), html.EscapeString(end), escName, nameWidth, float64(nameWidth)-2.5,
				html.EscapeString(start), html.EscapeString(end))
		} else if editorType == "color" {
			colorCode := "#" + html.EscapeString(sanitizeDesignerColorHex(defaultValue))
			svg = fmt.Sprintf(`<svg fill="none" height="50" stroke="none" width="275" xmlns="http://www.w3.org/2000/svg"><rect fill="#f8f9f3" height="50" width="275" x="0" y="0"/> <text fill="#555555" font-family="Arial" font-size="14" x="5" y="18">%s</text><circle cx="%d" cy="8" fill="#ffffff" r="6" stroke="#bbbbb9" stroke-width="1"/><text fill="#808080" font-family="Arial" font-size="9" x="%f" y="12">?</text><circle cx="15" cy="35" r="9" fill="%s" stroke="#000000" stroke-width="1" /><text fill="#555555" font-family="Arial" font-size="12" x="35" y="39">Default</text></svg>`,
				escName, nameWidth, float64(nameWidth)-2.5, colorCode)
		} else if editorType == "boolean" {
			isTrue := defaultValue == "True" || defaultValue == "true"
			rectXML := `<rect x="5" y="25" width="16" height="16" rx="2" fill="#fff" stroke="#808080" stroke-width="1" />`
			checkmarkXML := ""
			if isTrue {
				rectXML = `<rect x="5" y="25" width="16" height="16" rx="2" fill="#0075ff" stroke="#9ac8f8" stroke-width="1" />`
				checkmarkXML = `<path d="M8 33 L12 37 L18 28" fill="none" stroke="#fff" stroke-width="2" />`
			}
			svg = fmt.Sprintf(`<svg fill="none" height="50" stroke="none" width="275" xmlns="http://www.w3.org/2000/svg"><rect fill="#f8f9f3" height="50" width="275" x="0" y="0"/> <text fill="#555555" font-family="Arial" font-size="14" x="5" y="18">%s</text><circle cx="%d" cy="8" fill="#ffffff" r="6" stroke="#bbbbb9" stroke-width="1"/><text fill="#808080" font-family="Arial" font-size="9" x="%f" y="12">?</text>%s%s</svg>`,
				escName, nameWidth, float64(nameWidth)-2.5, rectXML, checkmarkXML)
		} else if editorType == "choices" || editorType == "typeface" {
			val := defaultValue
			if editorType == "typeface" && defaultValue == "0" {
				val = "default..."
			}
			val = html.EscapeString(truncateVal(val, 23))
			boxWidth := int(5.0 + MeasureTextWidth(val+" ▾") + 5.0)
			svg = fmt.Sprintf(`<svg fill="none" height="60" stroke="none" width="275" xmlns="http://www.w3.org/2000/svg"><rect x="0" y="0" width="275" height="60" fill="#f8f9f3" /><text fill="#555555" font-family="Arial" font-size="14" x="5" y="18">%s</text><circle cx="%d" cy="8" fill="#ffffff" r="6" stroke="#bbbbb9" stroke-width="1"/><text fill="#808080" font-family="Arial" font-size="9" x="%f" y="12">?</text><rect fill="#ffffff" height="25" width="%d" rx="2" ry="2" stroke="#bbbbb9" stroke-width="1" x="5" y="25"/><text fill="#555555" font-family="Arial" font-size="12" x="10" y="41">%s ▾</text></svg>`,
				escName, nameWidth, float64(nameWidth)-2.5, boxWidth, val)
		} else {
			val := defaultValue
			if editorType == "asset" {
				val = "None..."
			}
			val = html.EscapeString(truncateVal(val, 20))
			svg = fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="275" height="60" fill="none" stroke="none"><rect x="0" y="0" width="275" height="60" fill="#f8f9f3" /><rect x="5" y="25" width="175" height="30" rx="5" ry="5" fill="#ffffff" stroke="#cccccc" stroke-width="1" /><text x="10" y="18" font-family="Arial" font-size="12" fill="#555555">%s</text><circle cx="%d" cy="10" r="7" fill="#ffffff" stroke="#bbbbb9" stroke-width="1" /><text x="%f" y="14" font-family="Arial" font-size="10" fill="#808080">?</text><text x="15" y="45" font-family="Arial" font-size="12" fill="#555555">%s</text></svg>`,
				escName, nameWidth, float64(nameWidth)-2.5, val)
		}

	case "kodular":
		nameWidth = int(3.0 + MeasureTextWidth(name))
		if editorType == "color" {
			colorCode := "#" + html.EscapeString(sanitizeDesignerColorHex(defaultValue))
			svg = fmt.Sprintf(`<svg width="300" height="70" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="70" width="300" x="0" y="0" /><rect x="10" y="20" width="280" height="40" rx="6" ry="6" fill="#ffffff" stroke="#000000" stroke-width="1" /><rect x="25" y="10" width="%d" height="15" fill="#ffffff" /><text x="30" y="21" font-family="Arial" font-size="12" fill="#000000">%s</text><circle cx="25" cy="40" r="7" fill="%s" stroke="#bbbbb9" stroke-width="1" /><text x="42" y="43" font-family="Arial" font-size="14" fill="#000000">%sFF</text></svg>`,
				nameWidth, escName, colorCode, strings.ToUpper(colorCode))
		} else if editorType == "asset" {
			svg = fmt.Sprintf(`<svg width="300" height="70" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="70" width="300" x="0" y="0" /><rect x="10" y="20" width="280" height="40" rx="6" ry="6" fill="#ffffff" stroke="#000000" stroke-width="1" /><rect x="25" y="10" width="%d" height="15" fill="#ffffff" /><text x="30" y="21" font-family="Arial" font-size="12" fill="#000000">%s</text><text x="15" y="45" font-family="Arial" font-size="14" fill="#000000">None</text><text x="175" y="45" font-family="Arial" font-size="14" fill="#000000">˅</text><line x1="200" y1="20" x2="200" y2="60" stroke="#000000" stroke-width="1"/><g transform="translate(210,24) scale(1.2)"><path d="M2 14.5C2 16.9853 4.01472 19 6.5 19H18.5C20.433 19 22 17.433 22 15.5C22 13.7367 20.6961 12.278 18.9999 12.0354C19.009 10.2322 18.3256 8.4261 16.9497 7.05025C14.2161 4.31658 9.78392 4.31658 7.05025 7.05025C6.15091 7.9496 5.54744 9.03278 5.23984 10.1788C3.36791 10.7238 2 12.4522 2 14.5Z" fill="#ffffff" stroke="#000000" stroke-width="2" stroke-linejoin="round"/><path d="M14.0002 11L12.0002 9M12.0002 9L10.0002 11M12.0002 9L12.0002 15" stroke="#000000" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"/></g><g transform="translate(245,24) scale(1.3)"><path d="M10.7071 10.7071C10.3166 11.0976 9.68342 11.0976 9.29289 10.7071C8.90237 10.3166 8.90237 9.68342 9.29289 9.29289L15.2929 3.29289C15.6834 2.90237 16.3166 2.90237 16.7071 3.29289C17.0976 3.68342 17.0976 4.31658 16.7071 4.70711L10.7071 10.7071Z" fill="#000000"/><path d="M15 15V11.5C15 10.9477 15.4477 10.5 16 10.5C16.5523 10.5 17 10.9477 17 11.5V16C17 16.5523 16.5523 17 16 17H4C3.44772 17 3 16.5523 3 16V4C3 3.44772 3.44772 3 4 3H8.5C9.05228 3 9.5 3.44772 9.5 4C9.5 4.55228 9.05228 5 8.5 5H5V15H15Z" fill="#000000"/><path d="M17 8C17 8.55228 16.5523 9 16 9C15.4477 9 15 8.55228 15 8V4C15 3.44772 15.4477 3 16 3C16.5523 3 17 3.44772 17 4V8Z" fill="#000000"/><path d="M12 5C11.4477 5 11 4.55228 11 4C11 3.44772 11.4477 3 12 3H16C16.5523 3 17 3.44772 17 4C17 4.55228 16.5523 5 16 5H12Z" fill="#000000"/></g></svg>`,
				nameWidth, escName)
		} else if editorType == "boolean" {
			isTrue := defaultValue == "True" || defaultValue == "true"
			rectXML := `<rect x="10" y="15" width="16" height="16" rx="2" fill="#fff" stroke="#808080" stroke-width="1" />`
			checkmarkXML := ""
			if isTrue {
				rectXML = `<rect x="10" y="15" width="16" height="16" rx="2" fill="#0075ff" stroke="#9ac8f8" stroke-width="1" />`
				checkmarkXML = `<path d="M12 20 L16 25 L23 19" fill="none" stroke="#fff" stroke-width="2" />`
			}
			svg = fmt.Sprintf(`<svg fill="none" height="40" stroke="none" width="300" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="40" width="300" x="0" y="0"/>%s%s<text fill="#555555" font-family="Arial" font-size="14" x="35" y="28">%s</text></svg>`,
				rectXML, checkmarkXML, escName)
		} else if editorType == "choices" || editorType == "typeface" {
			val := defaultValue
			if editorType == "typeface" && defaultValue == "0" {
				val = "Default"
			}
			val = html.EscapeString(truncateVal(val, 30))
			svg = fmt.Sprintf(`<svg width="300" height="70" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="70" width="300" x="0" y="0" /><rect x="10" y="20" width="280" height="40" rx="6" ry="6" fill="#ffffff" stroke="#000000" stroke-width="1" /><rect x="25" y="10" width="%d" height="15" fill="#ffffff" /><text x="30" y="21" font-family="Arial" font-size="12" fill="#000000">%s</text><text x="15" y="43" font-family="Arial" font-size="14" fill="#000000">%s</text><text x="270" y="45" font-family="Arial" font-size="14" width="20" fill="#000000">˅</text></svg>`,
				nameWidth, escName, val)
		} else {
			val := html.EscapeString(truncateVal(defaultValue, 25))
			if val != "" {
				svg = fmt.Sprintf(`<svg width="300" height="70" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="70" width="300" x="0" y="0" /><rect x="10" y="20" width="280" height="40" rx="6" ry="6" fill="#ffffff" stroke="#000000" stroke-width="1" /><rect x="25" y="10" width="%d" height="15" fill="#ffffff" /><text x="30" y="21" font-family="Arial" font-size="12" fill="#000000">%s</text><text x="15" y="45" font-family="Arial" font-size="16" fill="#000000">%s</text></svg>`,
					nameWidth, escName, val)
			} else {
				svg = fmt.Sprintf(`<svg width="300" height="60" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="60" width="300" x="0" y="0" /><rect x="10" y="10" width="280" height="40" rx="6" ry="6" fill="#ffffff" stroke="#000000" stroke-width="1" /><text x="15" y="35" font-family="Arial" font-size="16" fill="#000000">%s</text></svg>`,
					escName)
			}
		}

	case "niotron":
		nameWidth = int(3.0 + MeasureTextWidth(name))
		if editorType == "color" {
			// Niotron shows the colour as #RRGGBBFF (full opacity,
			// exactly like the Kodular and Android Builder
			// branches): the old "#01%s" read as ARGB with alpha
			// 01, nearly transparent.
			colorCode := html.EscapeString(sanitizeDesignerColorHex(defaultValue))
			svg = fmt.Sprintf(`<svg width="310" height="70" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="70" width="310" x="0" y="0" /><rect x="10" y="12" width="280" height="50" rx="2" ry="2" fill="#ffffff" stroke="#e1e1e1" stroke-width="2" /><rect x="25" y="11" width="%d" height="15" fill="#ffffff" /><text x="30" y="16" font-family="Arial" font-size="12" fill="#828282">%s</text><circle cx="299" cy="10" fill="#ffffff" r="5" stroke="#4a4a4a" stroke-width="2"/><text x="298" y="14" fill="#000000" font-family="Arial" font-size="11">i</text><circle cx="33" cy="40" r="8" fill="#%s" stroke="#000000" stroke-width="2" /><text x="53" y="43" font-family="Arial" font-size="14" fill="#000000">#%sFF</text></svg>`,
				nameWidth, escName, colorCode, strings.ToUpper(colorCode))
		} else if editorType == "boolean" {
			isTrue := defaultValue == "True" || defaultValue == "true"
			rectXML := `<rect x="23" y="15" width="16" height="16" rx="0" fill="#fff" stroke="#000000" stroke-width="1" />`
			checkmarkXML := ""
			if isTrue {
				rectXML = `<rect x="23" y="15" width="16" height="16" rx="0" fill="#6200ee" stroke="#6200ee" stroke-width="1" />`
				checkmarkXML = `<path d="M26 21 L29 27 L39 18" fill="none" stroke="#fff" stroke-width="2" />`
			}
			svg = fmt.Sprintf(`<svg fill="none" height="40" stroke="none" width="310" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="40" width="310" x="0" y="0"/>%s%s<text fill="#555555" font-family="Arial" font-size="14" x="53" y="28">%s</text><circle cx="%d" cy="11" fill="#ffffff" r="5" stroke="#4a4a4a" stroke-width="2"/><text x="%d" y="16" fill="#000000" font-family="Arial" font-size="11">i</text></svg>`,
				rectXML, checkmarkXML, escName, nameWidth+57, nameWidth+56)
		} else if editorType == "choices" || editorType == "asset" || editorType == "typeface" {
			val := defaultValue
			if editorType == "typeface" && defaultValue == "0" {
				val = "Default"
			}
			if val == "" {
				val = "None"
			} else {
				val = html.EscapeString(truncateVal(val, 25))
			}
			arrowX := int(30.0 + MeasureTextWidth(val) + 10.0)
			svg = fmt.Sprintf(`<svg width="310" height="70" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="70" width="310" x="0" y="0" /><rect x="10" y="12" width="280" height="50" rx="2" ry="2" fill="#ffffff" stroke="#e1e1e1" stroke-width="2" /><rect x="25" y="11" width="%d" height="15" fill="#ffffff" /><text x="30" y="16" font-family="Arial" font-size="12" fill="#828282">%s</text><circle cx="299" cy="10" fill="#ffffff" r="5" stroke="#4a4a4a" stroke-width="2"/><text x="298" y="14" fill="#000000" font-family="Arial" font-size="11">i</text><text x="30" y="40" fill="#000000" font-family="Arial" font-size="15">%s</text><text x="%d" y="40" fill="#828282" font-family="Arial" font-size="14">˅</text></svg>`,
				nameWidth, escName, val, arrowX)
		} else if defaultValue != "" {
			val := html.EscapeString(truncateVal(defaultValue, 25))
			svg = fmt.Sprintf(`<svg width="310" height="70" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="70" width="310" x="0" y="0" /><rect x="10" y="12" width="280" height="50" rx="2" ry="2" fill="#ffffff" stroke="#e1e1e1" stroke-width="2" /><rect x="25" y="11" width="%d" height="15" fill="#ffffff" /><text x="30" y="16" font-family="Arial" font-size="12" fill="#828282">%s</text><circle cx="299" cy="10" fill="#ffffff" r="5" stroke="#4a4a4a" stroke-width="2"/><text x="298" y="14" fill="#000000" font-family="Arial" font-size="11">i</text><text x="30" y="43" fill="#000000" font-family="Arial" font-size="15">%s</text></svg>`,
				nameWidth, escName, val)
		} else {
			svg = fmt.Sprintf(`<svg width="310" height="70" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="70" width="310" x="0" y="0" /><rect x="10" y="12" width="280" height="50" rx="2" ry="2" fill="#ffffff" stroke="#e1e1e1" stroke-width="2" /><circle cx="299" cy="10" fill="#ffffff" r="5" stroke="#4a4a4a" stroke-width="2"/><text x="298" y="14" fill="#000000" font-family="Arial" font-size="11">i</text><text x="24" y="40" font-family="Arial" font-size="15" fill="#828282">%s</text></svg>`,
				escName)
		}

	case "androidbuilder":
		if editorType == "color" {
			colorCode := html.EscapeString(sanitizeDesignerColorHex(defaultValue))
			svg = fmt.Sprintf(`<svg width="300" height="80" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="80" width="300" x="0" y="0" /><text x="10" y="20" font-family="Arial" font-size="14" fill="#000000">%s</text><rect x="10" y="30" width="280" height="40" rx="1" ry="1" fill="#ffffff" stroke="#000000" stroke-width="0.7" /><rect x="20" y="40" width="20" height="20" rx="1" ry="1" fill="#%s" stroke="#000000" stroke-width="0.3" /><text x="55" y="55" font-family="Arial" font-size="14" fill="#000000">#%sFF</text></svg>`,
				escName, colorCode, strings.ToUpper(colorCode))
		} else if editorType == "boolean" {
			isTrue := defaultValue == "True" || defaultValue == "true"
			rectXML := `<rect x="15" y="25" width="16" height="16" rx="2" fill="#fff" stroke="#808080" stroke-width="1" />`
			checkmarkXML := ""
			if isTrue {
				rectXML = `<rect x="15" y="25" width="16" height="16" rx="2" fill="#0075ff" stroke="#9ac8f8" stroke-width="1" />`
				checkmarkXML = `<path d="M17 30 L21 36 L30 28" fill="none" stroke="#fff" stroke-width="2" />`
			}
			svg = fmt.Sprintf(`<svg fill="none" height="50" stroke="none" width="300" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="50" width="300" x="0" y="0"/> <text fill="#555555" font-family="Arial" font-size="14" x="10" y="18">%s</text>%s%s</svg>`,
				escName, rectXML, checkmarkXML)
		} else {
			val := defaultValue
			if editorType == "asset" {
				val = "None..."
			} else if editorType == "typeface" && defaultValue == "0" {
				val = "default..."
			}
			if editorType == "choices" && val != "" {
				val = val + " ▾"
			}
			if val != "" {
				val = html.EscapeString(truncateVal(val, 28))
				val = fmt.Sprintf(`<text x="20" y="55" font-family="Arial" font-size="14" fill="#000000">%s</text>`, val)
			}
			svg = fmt.Sprintf(`<svg width="300" height="80" xmlns="http://www.w3.org/2000/svg"><rect fill="#ffffff" height="80" width="300" x="0" y="0" /><text x="10" y="20" font-family="Arial" font-size="14" fill="#000000">%s</text><rect x="10" y="30" width="280" height="40" rx="1" ry="1" fill="#ffffff" stroke="#000000" stroke-width="0.7" />%s</svg>`,
				escName, val)
		}
	}

	return svg
}

func GenerateHelperSVG(platform string, tag string, defaultOpt string) string {
	errorBg := "#BF4343"
	errorHighlight := "#E5B4B4"
	switch platform {
	case "androidbuilder":
		errorBg = "#FF4500"
		errorHighlight = "#FFB599"
	}

	tagWidth := MeasureTextWidth(tag)
	optWidth := MeasureTextWidth(defaultOpt)
	arrowWidth := MeasureTextWidth("▾")
	blockWidth := tagWidth + optWidth + arrowWidth + 41.0
	svgWidth := blockWidth + 8.0

	dropdownXML := drawHelperDropdown(tag, defaultOpt, 8.0, 0.0, blockWidth, tagWidth, optWidth, false, errorBg, errorHighlight)

	return fmt.Sprintf(`<svg width="%f" height="26" xmlns="http://www.w3.org/2000/svg">%s</svg>`, svgWidth, dropdownXML)
}

// WriteBlockPNG rasterizes an SVG block to a PNG file. (It used to be
// called WriteSVGFile, but it never writes an .svg — the destination's
// .svg suffix is replaced with .png.)
func WriteBlockPNG(destPath string, content string) error {
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	pngPath := strings.TrimSuffix(destPath, ".svg") + ".png"
	return RasterizeSVGToPNG([]byte(content), pngPath)
}

// Component JSON structure mappings

type ComponentDesignerProperty struct {
	Name         string `json:"name"`
	EditorType   string `json:"editorType"`
	DefaultValue string `json:"defaultValue"`
}

type ComponentProperty struct {
	Name             string       `json:"name"`
	Type             string       `json:"type"`
	RW               string       `json:"rw"`
	DefaultValue     string       `json:"defaultValue,omitempty"`
	DefaultValueType string       `json:"defaultValueType,omitempty"`
	Helper           *BlockHelper `json:"helper,omitempty"`
	IsColor          bool         `json:"isColor,omitempty"`
	ShadowType       string       `json:"shadowType,omitempty"`
}

type BlockHelper struct {
	Type string      `json:"type"`
	Data *HelperData `json:"data,omitempty"`
}

type HelperData struct {
	Tag        string `json:"tag"`
	DefaultOpt string `json:"defaultOpt,omitempty"`
}

type ComponentEvent struct {
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Params      []MethodParam `json:"params,omitempty"`
}

type ComponentMethod struct {
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	ReturnType  string        `json:"returnType,omitempty"`
	Params      []MethodParam `json:"params,omitempty"`
	Helper      *BlockHelper  `json:"helper,omitempty"`
}

type MethodParam struct {
	Name             string       `json:"name"`
	Type             string       `json:"type"`
	DefaultValue     string       `json:"defaultValue,omitempty"`
	DefaultValueType string       `json:"defaultValueType,omitempty"`
	Helper           *BlockHelper `json:"helper,omitempty"`
	IsColor          bool         `json:"isColor,omitempty"`
	ShadowType       string       `json:"shadowType,omitempty"`
}

type ComponentMetadata struct {
	Name            string                      `json:"name"`
	Type            string                      `json:"type"`
	IconName        string                      `json:"iconName"`
	Events          []ComponentEvent            `json:"events,omitempty"`
	Methods         []ComponentMethod           `json:"methods,omitempty"`
	BlockProperties []ComponentProperty         `json:"blockProperties,omitempty"`
	Properties      []ComponentDesignerProperty `json:"properties,omitempty"`
}
