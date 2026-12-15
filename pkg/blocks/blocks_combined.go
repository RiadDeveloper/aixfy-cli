package blocks

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"sort"
)

// combinedGap is the vertical gap between stacked blocks — and
// between stacked components in components.png.
const combinedGap = 8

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
	return writeCombinedBlocksImageOrdered(compDir, ordered, nil)
}

func writeCombinedBlocksImageOrdered(compDir string, ordered []string, cache *pngCache) error {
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
	// No blocks left (a renamed/removed block, or every block
	// gone) is handled inside stackPathsToPNG: the stale combined
	// image is removed instead of being left in place.
	return stackPathsToPNGCached(compDir, "blocks.png", paths, cache)
}

// WriteComponentsImage stacks every component's blocks.png in a
// builder's blocks directory into a single image — the whole
// extension's blocks in one picture, in components.json order
// (compNames). Each component's blocks appear exactly as in its own
// blocks.png (same block rendering, same spacing), one component
// after another with the same 8px gap between components as between
// blocks. The result is written to components.png in platformDir. A
// component with no blocks (no blocks.png) is skipped; if no
// component has blocks, a stale components.png is removed instead.
func WriteComponentsImage(platformDir string, compNames []string) error {
	return writeComponentsImage(platformDir, compNames, nil)
}

func writeComponentsImage(platformDir string, compNames []string, cache *pngCache) error {
	var paths []string
	for _, name := range compNames {
		p := filepath.Join(platformDir, name, "blocks.png")
		if _, err := os.Stat(p); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return fmt.Errorf("failed to stat block image %s: %w", p, err)
		}
		paths = append(paths, p)
	}
	// A component with no blocks (no blocks.png) is skipped above;
	// when no component has blocks at all the stale components.png
	// is removed inside stackPathsToPNG instead of being left.
	return stackPathsToPNGCached(platformDir, "components.png", paths, cache)
}

// stackPathsToPNG decodes the PNGs in paths, stacks them vertically
// and writes the result atomically to dir/name. It is the shared
// tail of the two stacking functions above, which used to repeat it:
// when paths is empty — or every PNG is unreadable — a stale file at
// the destination is removed instead of being left in place.
func stackPathsToPNG(dir, name string, paths []string) error {
	return stackPathsToPNGCached(dir, name, paths, nil)
}

// stackPathsToPNGCached is stackPathsToPNG with the per-block PNG
// content cache (png_cache.go): the combined image is a pure
// function of its ordered input PNGs, so a hit on their hashes
// serves the stored stacked bytes and skips decode + stack +
// encode. Input bytes are read and hashed either way (cheap
// next to decoding them); a corrupt input still fails loudly in
// decodePNGs on the miss path exactly as before.
func stackPathsToPNGCached(dir, name string, paths []string, cache *pngCache) error {
	if len(paths) == 0 {
		_ = os.Remove(filepath.Join(dir, name))
		return nil
	}
	key := ""
	if cache != nil {
		hashes := make([]string, 0, len(paths))
		for _, p := range paths {
			data, err := os.ReadFile(p)
			if err != nil {
				// Let decodePNGs produce the loud error below.
				hashes = nil
				break
			}
			sum := sha256.Sum256(data)
			hashes = append(hashes, hex.EncodeToString(sum[:]))
		}
		if hashes != nil {
			key = cache.combinedKey(name, hashes)
			if data, ok := cache.get(key); ok {
				return writeBytesAtomic(dir, name, data)
			}
		}
	}
	imgs, err := decodePNGs(paths)
	if err != nil {
		return err
	}
	if len(imgs) == 0 {
		// Every PNG was unreadable: same as having no blocks.
		_ = os.Remove(filepath.Join(dir, name))
		return nil
	}
	if key == "" {
		return writePNGAtomic(dir, name, stackImages(imgs))
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, stackImages(imgs)); err != nil {
		return err
	}
	cache.put(key, buf.Bytes())
	return writeBytesAtomic(dir, name, buf.Bytes())
}

// decodePNGs opens and decodes each PNG in paths, in order. A corrupt
// block image used to be silently dropped from the combined image
// with a successful build; fail and name it instead.
func decodePNGs(paths []string) ([]image.Image, error) {
	imgs := make([]image.Image, 0, len(paths))
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return nil, fmt.Errorf("failed to open block image %s: %w", p, err)
		}
		img, err := png.Decode(f)
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("failed to decode block image %s: %w", p, err)
		}
		imgs = append(imgs, img)
	}
	return imgs, nil
}

// stackImages stacks images vertically in order, with an 8px gap
// between them, on a white background. The width is the widest
// image; narrower images sit at the left edge, exactly as in
// blocks.png.
func stackImages(imgs []image.Image) *image.RGBA {
	width := 0
	height := 0
	for _, img := range imgs {
		if img.Bounds().Dx() > width {
			width = img.Bounds().Dx()
		}
		height += img.Bounds().Dy() + combinedGap
	}
	height -= combinedGap // no trailing gap

	out := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(out, out.Bounds(), &image.Uniform{color.White}, image.Point{}, draw.Src)
	y := 0
	for _, img := range imgs {
		draw.Draw(out, image.Rect(0, y, img.Bounds().Dx(), y+img.Bounds().Dy()), img, image.Point{}, draw.Over)
		y += img.Bounds().Dy() + combinedGap
	}
	return out
}

// writePNGAtomic encodes img to a temp file in dir and renames it
// into place, so a failure mid-encode never leaves a corrupt image
// behind.
func writePNGAtomic(dir, name string, img image.Image) error {
	tmpFile, err := os.CreateTemp(dir, "blocks-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmpFile.Name()
	if err := png.Encode(tmpFile, img); err != nil {
		tmpFile.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	// CreateTemp makes the temp file 0600; without a chmod the
	// renamed PNG ends up 0600. Preserve the mode the file
	// already had, or 0644 for a new file, so a replace never
	// silently changes who can read it.
	dest := filepath.Join(dir, name)
	mode := os.FileMode(0644)
	if fi, err := os.Stat(dest); err == nil {
		mode = fi.Mode().Perm()
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
