package blocks

import (
	"fmt"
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
// the same directory. If the directory has no PNGs, a stale blocks.png
// from an earlier build is removed instead of being left in place.
func WriteCombinedBlocksImage(compDir string) error {
	return WriteCombinedBlocksImageOrdered(compDir, nil)
}

// WriteCombinedBlocksImageOrdered is WriteCombinedBlocksImage with an
// explicit block order: ordered lists per-block PNGs as paths relative
// to compDir ("Event/Foo.png", "Method/Bar.png", ...) in components.json
// order. When ordered is nil, the PNGs are globbed in the fixed
// Event→Method→Getter→Setter→Designer→Helper order instead.
func WriteCombinedBlocksImageOrdered(compDir string, ordered []string) error {
	var paths []string
	if ordered != nil {
		for _, rel := range ordered {
			paths = append(paths, filepath.Join(compDir, rel))
		}
	} else {
		typeOrder := []string{"Event", "Method", "Getter", "Setter", "Designer", "Helper"}
		for _, t := range typeOrder {
			entries, err := filepath.Glob(filepath.Join(compDir, t, "*.png"))
			if err != nil {
				continue
			}
			sort.Strings(entries)
			paths = append(paths, entries...)
		}
	}
	if len(paths) == 0 {
		// No blocks left (a renamed/removed block, or every block
		// gone): remove the stale combined image instead of leaving
		// the old blocks.png in place.
		_ = os.Remove(filepath.Join(compDir, "blocks.png"))
		return nil
	}

	const gap = 8
	imgs := make([]image.Image, 0, len(paths))
	width := 0
	height := 0
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return fmt.Errorf("failed to open block image %s: %w", p, err)
		}
		img, err := png.Decode(f)
		f.Close()
		if err != nil {
			// A corrupt block image used to be silently dropped
			// from blocks.png with a successful build; fail and
			// name it instead.
			return fmt.Errorf("failed to decode block image %s: %w", p, err)
		}
		imgs = append(imgs, img)
		if img.Bounds().Dx() > width {
			width = img.Bounds().Dx()
		}
		height += img.Bounds().Dy() + gap
	}
	if len(imgs) == 0 {
		// Every PNG was unreadable: same as having no blocks.
		_ = os.Remove(filepath.Join(compDir, "blocks.png"))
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

	// Atomic write: encode to a temp file in the same directory and
	// rename into place, so a failure mid-encode never leaves a
	// corrupt blocks.png behind.
	tmpFile, err := os.CreateTemp(compDir, "blocks-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmpFile.Name()
	if err := png.Encode(tmpFile, out); err != nil {
		tmpFile.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(compDir, "blocks.png")); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
