package blocks

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/fogleman/gg"
	"github.com/golang/freetype/truetype"
	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
	"golang.org/x/image/font"
)

// XML structures for parsing SVG texts

type SVGTSpan struct {
	X       string `xml:"x,attr"`
	Y       string `xml:"y,attr"`
	Dx      string `xml:"dx,attr"`
	Dy      string `xml:"dy,attr"`
	Fill    string `xml:"fill,attr"`
	Content string `xml:",chardata"`
}

type SVGText struct {
	X         string     `xml:"x,attr"`
	Y         string     `xml:"y,attr"`
	Transform string     `xml:"transform,attr"`
	Fill      string     `xml:"fill,attr"`
	FontSize  string     `xml:"font-size,attr"`
	TSpans    []SVGTSpan `xml:"tspan"`
	Content   string     `xml:",chardata"`
}

type SVGDoc struct {
	XMLName xml.Name  `xml:"svg"`
	Texts   []SVGText `xml:"text"`
}

// Global font cache for different sizes. Guarded by fontCacheMu;
// getFontFace is the only writer. Cached faces themselves are NOT
// safe to draw with concurrently (freetype keeps mutable glyph
// state with no internal lock), so the draw loop in
// RasterizeSVGToPNG serialises on textMu below — the cache lock
// only guards lookup/creation, never drawing.
var fontFaceCache = make(map[float64]font.Face)
var fontCacheMu sync.Mutex
var textMu sync.Mutex
var parsedTTF *truetype.Font

func init() {
	parsedTTF = loadFont()
}

func getFontFace(size float64) font.Face {
	fontCacheMu.Lock()
	defer fontCacheMu.Unlock()
	if face, exists := fontFaceCache[size]; exists {
		return face
	}
	face := truetype.NewFace(parsedTTF, &truetype.Options{
		Size: size,
		DPI:  72,
	})
	fontFaceCache[size] = face
	return face
}

func drawGear(ctx *gg.Context, cx, cy, r float64, color string) {
	// Sample the background color FIRST, before drawing the gear (which would overwrite it)
	bounds := ctx.Image().Bounds()
	ix := int(cx)
	iy := int(cy)
	if ix < bounds.Min.X {
		ix = bounds.Min.X
	} else if ix >= bounds.Max.X {
		ix = bounds.Max.X - 1
	}
	if iy < bounds.Min.Y {
		iy = bounds.Min.Y
	} else if iy >= bounds.Max.Y {
		iy = bounds.Max.Y - 1
	}
	bgCol := ctx.Image().At(ix, iy)

	ro := r
	ri := r * 0.75
	rh := r * 0.35

	// Draw the hub (inner circle)
	ctx.DrawCircle(cx, cy, ri)
	ctx.SetHexColor(color)
	ctx.Fill()

	// Draw 8 teeth
	numTeeth := 8
	wi := math.Pi / 16.0
	wo := math.Pi / 24.0

	for i := 0; i < numTeeth; i++ {
		theta := float64(i) * math.Pi / 4.0

		x1 := cx + ri*math.Cos(theta-wi)
		y1 := cy + ri*math.Sin(theta-wi)
		x2 := cx + ro*math.Cos(theta-wo)
		y2 := cy + ro*math.Sin(theta-wo)
		x3 := cx + ro*math.Cos(theta+wo)
		y3 := cy + ro*math.Sin(theta+wo)
		x4 := cx + ri*math.Cos(theta+wi)
		y4 := cy + ri*math.Sin(theta+wi)

		ctx.NewSubPath()
		ctx.MoveTo(x1, y1)
		ctx.LineTo(x2, y2)
		ctx.LineTo(x3, y3)
		ctx.LineTo(x4, y4)
		ctx.ClosePath()
		ctx.SetHexColor(color)
		ctx.Fill()
	}

	// Draw the center hole
	ctx.SetColor(bgCol)
	ctx.DrawCircle(cx, cy, rh)
	ctx.Fill()
}

func drawStringWithTriangle(ctx *gg.Context, text string, x, y, fontSize float64, color string, fontFace font.Face) float64 {
	ctx.SetFontFace(fontFace)
	ctx.SetHexColor(color)

	currX := x
	runes := []rune(text)
	var pending strings.Builder

	flushPending := func() {
		if pending.Len() > 0 {
			str := pending.String()
			ctx.SetHexColor(color)
			ctx.DrawString(str, currX, y)
			drawer := font.Drawer{Face: fontFace}
			wAdvance := float64(drawer.MeasureString(str) >> 6)
			currX += wAdvance * 1.045
			pending.Reset()
		}
	}

	for _, r := range runes {
		switch r {
		case '▾':
			flushPending()
			// Draw triangle ▾ manually
			triW := fontSize * 0.52
			triH := triW * 0.55
			topY := (y - fontSize*0.30) - triH/2.0

			ctx.NewSubPath()
			ctx.MoveTo(currX, topY)
			ctx.LineTo(currX+triW, topY)
			ctx.LineTo(currX+triW/2.0, topY+triH)
			ctx.ClosePath()
			ctx.SetHexColor(color)
			ctx.Fill()

			currX += (triW + 3.0) * 1.045
		case '⚙':
			flushPending()
			// Draw gear ⚙ manually
			rVal := fontSize * 0.40
			gearW := rVal * 2.0
			// Precisely align gear center with the container rect (center is at tx+18, ty+12)
			// since currX = tx + 11.0, y = ty + 18.0
			cx := currX + 7.0
			cy := y - 6.0

			drawGear(ctx, cx, cy, rVal, color)

			currX += (gearW + 4.0) * 1.045
		default:
			pending.WriteRune(r)
		}
	}
	flushPending()
	return currX
}

// RasterizeSVGToPNG takes an SVG XML byte slice, renders it to PNG at destPath, and overlays text.
func RasterizeSVGToPNG(svgBytes []byte, destPath string) error {
	img, err := rasterizeSVG(svgBytes)
	if err != nil {
		return err
	}
	// Write out to PNG file, atomically (writePNGAtomic: temp
	// file + rename): the old code created destPath directly and
	// encoded into it, so a failed encode or a killed build left
	// a truncated PNG behind and the combiner then failed loudly
	// on the corrupt file. A failure here now leaves the previous
	// good PNG untouched.
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create directory for PNG: %w", err)
	}
	if err := writePNGAtomic(dir, filepath.Base(destPath), img); err != nil {
		return fmt.Errorf("failed to write PNG file: %w", err)
	}
	return nil
}

// rasterizeSVG renders an SVG to an in-memory image: shapes via
// oksvg, text overlaid via gg. Split from RasterizeSVGToPNG so
// the PNG cache (png_cache.go) can encode the same image to
// bytes it stores and serves on later builds.
func rasterizeSVG(svgBytes []byte) (image.Image, error) {
	// 1. Render SVG shapes using oksvg
	icon, err := oksvg.ReadIconStream(bytes.NewReader(svgBytes))
	if err != nil {
		return nil, fmt.Errorf("failed to read SVG: %w", err)
	}

	w := int(icon.ViewBox.W)
	h := int(icon.ViewBox.H)
	if w <= 0 || h <= 0 {
		w, h = 240, 40 // fallback defaults
	}

	// Create image canvas
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	scanner := rasterx.NewScannerGV(w, h, img, img.Bounds())
	dasher := rasterx.NewDasher(w, h, scanner)

	// Draw shapes
	icon.SetTarget(0, 0, float64(w), float64(h))
	icon.Draw(dasher, 1.0)

	// 2. Overlay text using gg. The SVG text is parsed first
	// (no shared state), then the draw loop runs under textMu:
	// cached freetype faces carry mutable glyph state with no
	// internal lock, so two goroutines must never draw with the
	// same face at once. The PNG encode and file write in step 3
	// run outside the lock — the old code held one global mutex
	// across all three, serialising every block's tail.
	var doc SVGDoc
	if err := xml.Unmarshal(svgBytes, &doc); err != nil {
		return nil, fmt.Errorf("failed to parse SVG XML text: %w", err)
	}

	textMu.Lock()
	ctx := gg.NewContextForImage(img)

	for _, textNode := range doc.Texts {
		// Resolve transform translate(tx, ty)
		tx, ty := 0.0, 0.0
		if textNode.Transform != "" {
			if strings.HasPrefix(textNode.Transform, "translate(") {
				// strip translate( and )
				cleaned := strings.TrimPrefix(textNode.Transform, "translate(")
				cleaned = strings.TrimSuffix(cleaned, ")")
				parts := strings.Split(cleaned, ",")
				if len(parts) == 2 {
					tx, _ = strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
					ty, _ = strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
				}
			}
		}

		startX, startY := 0.0, 0.0
		if textNode.X != "" {
			startX, _ = strconv.ParseFloat(textNode.X, 64)
		}
		if textNode.Y != "" {
			startY, _ = strconv.ParseFloat(textNode.Y, 64)
		}

		currX := tx + startX
		currY := ty + startY

		// Resolve font size
		fontSize := 11.0 // default
		if textNode.FontSize != "" {
			if strings.HasSuffix(textNode.FontSize, "pt") {
				pt, _ := strconv.ParseFloat(strings.TrimSuffix(textNode.FontSize, "pt"), 64)
				fontSize = pt * 1.3333333333333333
			} else {
				fontSize, _ = strconv.ParseFloat(strings.TrimSuffix(textNode.FontSize, "px"), 64)
			}
		}

		fontFace := getFontFace(fontSize)
		ctx.SetFontFace(fontFace)

		// Set text color
		fillColor := "#ffffff" // default
		if textNode.Fill != "" {
			fillColor = parseSVGColor(textNode.Fill)
		}

		// Handle simple text (no tspans)
		if len(textNode.TSpans) == 0 && textNode.Content != "" {
			drawStringWithTriangle(ctx, textNode.Content, currX, currY, fontSize, fillColor, fontFace)
			continue
		}

		// Handle tspans
		for _, tspan := range textNode.TSpans {
			if tspan.X != "" {
				val, _ := strconv.ParseFloat(tspan.X, 64)
				currX = tx + val
			}
			if tspan.Y != "" {
				val, _ := strconv.ParseFloat(tspan.Y, 64)
				currY = ty + val
			}
			if tspan.Dx != "" {
				val, _ := strconv.ParseFloat(tspan.Dx, 64)
				currX += val * 1.045
			}
			if tspan.Dy != "" {
				val, _ := strconv.ParseFloat(tspan.Dy, 64)
				currY += val
			}

			tspanColor := fillColor
			if tspan.Fill != "" {
				tspanColor = parseSVGColor(tspan.Fill)
			}

			currX = drawStringWithTriangle(ctx, tspan.Content, currX, currY, fontSize, tspanColor, fontFace)
		}
	}
	textMu.Unlock()

	// The PNG encode + disk write happen in the caller, outside
	// the text lock: encode and I/O never serialise behind the
	// draw loop.
	return ctx.Image(), nil
}

func parseSVGColor(c string) string {
	c = strings.TrimSpace(strings.ToLower(c))
	switch c {
	case "white":
		return "#ffffff"
	case "black":
		return "#000000"
	case "none":
		return ""
	case "red":
		return "#ff0000"
	case "green":
		return "#00ff00"
	case "blue":
		return "#0000ff"
	default:
		if c != "" && !strings.HasPrefix(c, "#") {
			if _, err := strconv.ParseUint(c, 16, 64); err == nil && (len(c) == 3 || len(c) == 6 || len(c) == 8) {
				return "#" + c
			}
		}
		return c
	}
}
