package blocks

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"sort"
)

// WriteCombinedBlocksImage stacks every per-block PNG in a component's
// blocks directory into a single image (all of the component's blocks,
// one picture — like Fast's blocks.png), so the whole set can be shared
// or posted without sending a dozen files. Blocks are stacked in the
// order Event, Method, Getter, Setter, Designer, Helper, with an 8px
// gap, on a white background. The result is written to blocks.png in
// the same directory. If the directory has no PNGs, nothing is written.
func WriteCombinedBlocksImage(compDir string) error {
	typeOrder := []string{"Event", "Method", "Getter", "Setter", "Designer", "Helper"}

	var paths []string
	for _, t := range typeOrder {
		entries, err := filepath.Glob(filepath.Join(compDir, t, "*.png"))
		if err != nil {
			continue
		}
		sort.Strings(entries)
		paths = append(paths, entries...)
	}
	if len(paths) == 0 {
		return nil
	}

	const gap = 8
	imgs := make([]image.Image, 0, len(paths))
	width := 0
	height := 0
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		img, err := png.Decode(f)
		f.Close()
		if err != nil {
			continue
		}
		imgs = append(imgs, img)
		if img.Bounds().Dx() > width {
			width = img.Bounds().Dx()
		}
		height += img.Bounds().Dy() + gap
	}
	if len(imgs) == 0 {
		return nil
	}
	height -= gap // no trailing gap

	out := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(out, out.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	y := 0
	for _, img := range imgs {
		draw.Draw(out, image.Rect(0, y, img.Bounds().Dx(), y+img.Bounds().Dy()), img, image.Point{}, draw.Over)
		y += img.Bounds().Dy() + gap
	}

	f, err := os.Create(filepath.Join(compDir, "blocks.png"))
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, out)
}
