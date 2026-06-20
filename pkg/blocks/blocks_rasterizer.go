package blocks

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"image"
	"image/png"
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

// Global font cache for different sizes
var fontFaceCache = make(map[float64]font.Face)
var parsedTTF *truetype.Font
var rasterMu sync.Mutex

func init() {
	parsedTTF = loadFont()
}

func getFontFace(size float64) font.Face {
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

// RasterizeSVGToPNG takes an SVG XML byte slice, renders it to PNG at destPath, and overlays text.
func RasterizeSVGToPNG(svgBytes []byte, destPath string) error {
	// 1. Render SVG shapes using oksvg
	icon, err := oksvg.ReadIconStream(bytes.NewReader(svgBytes))
	if err != nil {
		return fmt.Errorf("failed to read SVG: %w", err)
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

	// 2. Overlay text using gg
	rasterMu.Lock()
	defer rasterMu.Unlock()
	ctx := gg.NewContextForImage(img)

	// Parse SVG XML for text elements
	var doc SVGDoc
	if err := xml.Unmarshal(svgBytes, &doc); err != nil {
		return fmt.Errorf("failed to parse SVG XML text: %w", err)
	}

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
				fontSize, _ = strconv.ParseFloat(textNode.FontSize, 64)
			}
		}

		fontFace := getFontFace(fontSize)
		ctx.SetFontFace(fontFace)

		// Set text color
		fillColor := "#ffffff" // default
		if textNode.Fill != "" {
			fillColor = textNode.Fill
		}

		// Handle simple text (no tspans)
		if len(textNode.TSpans) == 0 && textNode.Content != "" {
			ctx.SetHexColor(fillColor)
			ctx.DrawString(strings.TrimSpace(textNode.Content), currX, currY)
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
				currX += val
			}
			if tspan.Dy != "" {
				val, _ := strconv.ParseFloat(tspan.Dy, 64)
				currY += val
			}

			tspanColor := fillColor
			if tspan.Fill != "" {
				tspanColor = tspan.Fill
			}
			ctx.SetHexColor(tspanColor)

			ctx.DrawString(tspan.Content, currX, currY)

			// Advance cursor X by tspan width
			drawer := font.Drawer{Face: fontFace}
			wAdvance := float64(drawer.MeasureString(tspan.Content) >> 6)
			currX += wAdvance
		}
	}

	// 3. Write out to PNG file
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("failed to create directory for PNG: %w", err)
	}

	outFile, err := os.Create(destPath)
	if err != nil {
		return fmt.Errorf("failed to create PNG file: %w", err)
	}
	defer outFile.Close()

	if err := png.Encode(outFile, ctx.Image()); err != nil {
		return fmt.Errorf("failed to encode PNG: %w", err)
	}

	return nil
}
