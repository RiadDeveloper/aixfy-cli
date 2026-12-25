package commands

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The three big setup payloads (CLI bundle, Termux bootstrap,
// native toolchain) used to ship as plain zip assets. A zip
// compresses every entry on its own, so the same class bytes
// repeated across hundreds of jars were paid for hundreds of
// times: the bundle alone was 402 MB in a 557 MB APK.
//
// They now ship as one solid XZ stream over a tar of the same
// files. Solid compression shares one dictionary across every
// file, which is where the saving is. Setup on the phone
// streams the tar straight to disk (BundleExtract), so no
// staged zip is written there either. Nothing is dropped:
// every file, mode and symlink from the zip is in the tar.
//
// The xz encoder is the system xz tool. Where it is missing
// (the phone rebuilding itself, a bare Windows box) the plain
// zip asset ships instead, exactly as before, and setup reads
// either form. The release machine has xz, so releases are
// always the small form.

const packageApkPayloadInfoAsset = "cli/aixfy-payload.info"
const packageApkBundleManifestAsset = "cli/bundle-manifest.json"

// One converted payload, ready to pack as an APK asset.
type packageApkPayload struct {
	asset    packageApkAsset
	total    int64            // uncompressed bytes of all files
	sizes    map[string]int64 // file name to size
	manifest []byte           // bundle manifest entry, when present
	xz       bool
}

// Converts one payload zip to a tar.xz asset in workDir. When
// xz is unavailable the original zip ships under its old name.
func convertPackageApkPayload(zipPath, xzAssetName, zipAssetName, workDir string) (*packageApkPayload, error) {
	p := &packageApkPayload{sizes: map[string]int64{}}
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, fmt.Errorf("cannot open payload %s: %v", zipPath, err)
	}
	defer r.Close()
	for _, f := range r.File {
		if f.FileInfo().IsDir() {
			continue
		}
		p.sizes[f.Name] = int64(f.UncompressedSize64)
		p.total += int64(f.UncompressedSize64)
		if f.Name == packageApkBundleManifest {
			rc, err := f.Open()
			if err != nil {
				return nil, err
			}
			p.manifest, err = io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return nil, err
			}
		}
	}

	xzPath, err := exec.LookPath("xz")
	if err != nil {
		p.asset = packageApkAsset{name: zipAssetName, path: zipPath}
		return p, nil
	}
	outPath := filepath.Join(workDir, filepath.Base(xzAssetName))
	// Solid XZ at preset 6 takes minutes on the bundle.
	// Cache by the source zip's hash, so a payload that did
	// not change (bootstrap, native toolchain, a rebuild of
	// the same bundle) is not compressed again. The format
	// version in the name retires old caches when the tar
	// layout changes.
	cachePath := payloadCachePath(zipPath)
	if cachePath != "" {
		if err := copyPayloadFile(cachePath, outPath); err == nil {
			p.asset = packageApkAsset{name: xzAssetName, path: outPath}
			p.xz = true
			return p, nil
		}
	}
	if err := writePayloadTarXz(r, xzPath, outPath); err != nil {
		return nil, fmt.Errorf("cannot compress payload %s: %v", zipPath, err)
	}
	if cachePath != "" {
		os.MkdirAll(filepath.Dir(cachePath), 0755)
		copyPayloadFile(outPath, cachePath+".tmp")
		os.Rename(cachePath+".tmp", cachePath)
	}
	p.asset = packageApkAsset{name: xzAssetName, path: outPath}
	p.xz = true
	return p, nil
}

// Streams the zip entries as a tar into xz. Modes and symlinks
// come from the zip external attributes, like setup read them
// from the central directory before.
func writePayloadTarXz(r *zip.ReadCloser, xzPath, outPath string) error {
	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	// Preset 6 with an 8 MiB dictionary: nearly the ratio of
	// -9 on these payloads, and the phone decoder only needs
	// the dictionary plus a little room.
	cmd := exec.Command(xzPath, "-6", "--lzma2=dict=8MiB", "-T2", "-c")
	cmd.Stdout = out
	stdin, err := cmd.StdinPipe()
	if err != nil {
		out.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		out.Close()
		return err
	}
	tw := tar.NewWriter(stdin)
	fixedTime := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	writeErr := func() error {
		for _, f := range r.File {
			mode := int64(f.ExternalAttrs>>16) & 0o7777
			hdr := &tar.Header{
				Name:    f.Name,
				Mode:    mode,
				ModTime: fixedTime,
				Format:  tar.FormatPAX,
			}
			if f.FileInfo().IsDir() {
				hdr.Typeflag = tar.TypeDir
				if hdr.Mode == 0 {
					hdr.Mode = 0o755
				}
				if err := tw.WriteHeader(hdr); err != nil {
					return err
				}
				continue
			}
			if hdr.Mode == 0 {
				hdr.Mode = 0o644
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			// A symlink entry holds its target as content.
			if f.ExternalAttrs>>16&0o170000 == 0o120000 {
				target, err := io.ReadAll(rc)
				rc.Close()
				if err != nil {
					return err
				}
				hdr.Typeflag = tar.TypeSymlink
				hdr.Linkname = string(target)
				hdr.Size = 0
				if err := tw.WriteHeader(hdr); err != nil {
					return err
				}
				continue
			}
			hdr.Typeflag = tar.TypeReg
			if isRepackable(f.Name, int64(f.UncompressedSize64)) {
				// A jar's entries are deflated one by one, so
				// the solid XZ stream cannot see inside it.
				// Ship it with stored entries instead and let
				// setup repack it deflated on the phone; the
				// entry contents never change.
				data, err := io.ReadAll(rc)
				rc.Close()
				if err != nil {
					return err
				}
				if packed, ok := storedZipForm(data); ok {
					hdr.Size = int64(len(packed))
					hdr.Format = tar.FormatPAX
					hdr.PAXRecords = map[string]string{"aixfy.repack": "zip"}
					if err := tw.WriteHeader(hdr); err != nil {
						return err
					}
					if _, err := tw.Write(packed); err != nil {
						return err
					}
					continue
				}
				hdr.Size = int64(len(data))
				if err := tw.WriteHeader(hdr); err != nil {
					return err
				}
				if _, err := tw.Write(data); err != nil {
					return err
				}
				continue
			}
			hdr.Size = int64(f.UncompressedSize64)
			if err := tw.WriteHeader(hdr); err != nil {
				rc.Close()
				return err
			}
			_, copyErr := io.Copy(tw, rc)
			rc.Close()
			if copyErr != nil {
				return copyErr
			}
		}
		return tw.Close()
	}()
	stdin.Close()
	waitErr := cmd.Wait()
	closeErr := out.Close()
	if writeErr != nil {
		return writeErr
	}
	if waitErr != nil {
		return fmt.Errorf("xz failed: %v", waitErr)
	}
	return closeErr
}

// The payload info asset: uncompressed totals for the setup
// space checks, and every bundle file size so a delta update
// can be planned before the stream starts.
func packageApkPayloadInfo(bundle, bootstrap, native *packageApkPayload) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "bundle_total=%d\n", bundle.total)
	fmt.Fprintf(&b, "bootstrap_total=%d\n", bootstrap.total)
	fmt.Fprintf(&b, "native_total=%d\n", native.total)
	b.WriteString("[bundle-entry-sizes]\n")
	names := make([]string, 0, len(bundle.sizes))
	for name := range bundle.sizes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		// Repacked jars land at a different size than the
		// original, so the delta size check must skip them
		// or every update re-extracts every big jar.
		if bundle.xz && isRepackable(name, bundle.sizes[name]) {
			fmt.Fprintf(&b, "%s\t%d\trepack\n", name, bundle.sizes[name])
		} else {
			fmt.Fprintf(&b, "%s\t%d\n", name, bundle.sizes[name])
		}
	}
	return []byte(b.String())
}

// Big zip-like files are worth opening up for the solid
// stream; small ones gain nothing.
func isRepackable(name string, size int64) bool {
	if size < 64*1024 {
		return false
	}
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".jar") ||
		strings.HasSuffix(lower, ".zip") ||
		strings.HasSuffix(lower, ".aar")
}

// The same zip with every entry stored, nested zip-like
// entries opened up the same way. Entry names, order and
// contents are untouched, so the canonical hash (jar
// security) and every class inside stay identical.
func storedZipForm(data []byte) ([]byte, bool) {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(r.File) == 0 {
		return nil, false
	}
	type entry struct {
		name    string
		attrs   uint32
		content []byte
		crc     uint32
		offset  uint64
	}
	entries := make([]entry, 0, len(r.File))
	for _, f := range r.File {
		e := entry{name: f.Name, attrs: f.ExternalAttrs}
		if !f.FileInfo().IsDir() {
			rc, err := f.Open()
			if err != nil {
				return nil, false
			}
			e.content, err = io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return nil, false
			}
			if isRepackable(f.Name, int64(len(e.content))) {
				if nested, ok := storedZipForm(e.content); ok {
					e.content = nested
				}
			}
			e.crc = crc32.ChecksumIEEE(e.content)
		}
		entries = append(entries, e)
	}
	// Written by hand, not with archive/zip: Go's writer always
	// puts a data descriptor after file entries, and Java's
	// ZipInputStream refuses those on stored entries. Sizes and
	// CRCs are known up front here, so plain local headers work.
	// Fixed 1980 timestamps keep the form deterministic.
	var buf bytes.Buffer
	zip64 := len(entries) > 0xffff
	for i := range entries {
		e := &entries[i]
		e.offset = uint64(buf.Len())
		size := uint64(len(e.content))
		big := size > 0xffffffff || e.offset > 0xffffffff
		zip64 = zip64 || big
		version := uint16(20)
		if big {
			version = 45
		}
		writeU32(&buf, 0x04034b50)
		writeU16(&buf, version)
		writeU16(&buf, 0x800) // UTF-8 names
		writeU16(&buf, zip.Store)
		writeU16(&buf, 0)    // time
		writeU16(&buf, 0x21) // date: 1980-01-01
		writeU32(&buf, e.crc)
		if big {
			writeU32(&buf, 0xffffffff)
			writeU32(&buf, 0xffffffff)
		} else {
			writeU32(&buf, uint32(size))
			writeU32(&buf, uint32(size))
		}
		writeU16(&buf, uint16(len(e.name)))
		if big {
			writeU16(&buf, 28)
			writeU16(&buf, 0x0001)
			writeU16(&buf, 24)
			writeU64(&buf, size)
			writeU64(&buf, size)
			writeU64(&buf, e.offset)
		} else {
			writeU16(&buf, 0)
		}
		buf.WriteString(e.name)
		buf.Write(e.content)
	}
	centralStart := uint64(buf.Len())
	for _, e := range entries {
		size := uint64(len(e.content))
		big := size > 0xffffffff || e.offset > 0xffffffff
		version := uint16(20)
		if big {
			version = 45
		}
		writeU32(&buf, 0x02014b50)
		writeU16(&buf, version)
		writeU16(&buf, version)
		writeU16(&buf, 0x800)
		writeU16(&buf, zip.Store)
		writeU16(&buf, 0)
		writeU16(&buf, 0x21)
		writeU32(&buf, e.crc)
		if big {
			writeU32(&buf, 0xffffffff)
			writeU32(&buf, 0xffffffff)
		} else {
			writeU32(&buf, uint32(size))
			writeU32(&buf, uint32(size))
		}
		writeU16(&buf, uint16(len(e.name)))
		if big {
			writeU16(&buf, 28)
		} else {
			writeU16(&buf, 0)
		}
		writeU16(&buf, 0) // comment
		writeU16(&buf, 0) // disk
		writeU16(&buf, 0) // internal attrs
		writeU32(&buf, e.attrs)
		if big {
			writeU32(&buf, 0xffffffff)
		} else {
			writeU32(&buf, uint32(e.offset))
		}
		buf.WriteString(e.name)
		if big {
			writeU16(&buf, 0x0001)
			writeU16(&buf, 24)
			writeU64(&buf, size)
			writeU64(&buf, size)
			writeU64(&buf, e.offset)
		}
	}
	centralSize := uint64(buf.Len()) - centralStart
	if zip64 {
		zip64Start := uint64(buf.Len())
		writeU32(&buf, 0x06064b50)
		writeU64(&buf, 44)
		writeU16(&buf, 45)
		writeU16(&buf, 45)
		writeU32(&buf, 0)
		writeU32(&buf, 0)
		writeU64(&buf, uint64(len(entries)))
		writeU64(&buf, uint64(len(entries)))
		writeU64(&buf, centralSize)
		writeU64(&buf, centralStart)
		writeU32(&buf, 0x07064b50)
		writeU32(&buf, 0)
		writeU64(&buf, zip64Start)
		writeU32(&buf, 1)
	}
	writeU32(&buf, 0x06054b50)
	writeU16(&buf, 0)
	writeU16(&buf, 0)
	if len(entries) > 0xffff {
		writeU16(&buf, 0xffff)
		writeU16(&buf, 0xffff)
	} else {
		writeU16(&buf, uint16(len(entries)))
		writeU16(&buf, uint16(len(entries)))
	}
	if centralSize > 0xffffffff {
		writeU32(&buf, 0xffffffff)
	} else {
		writeU32(&buf, uint32(centralSize))
	}
	if centralStart > 0xffffffff {
		writeU32(&buf, 0xffffffff)
	} else {
		writeU32(&buf, uint32(centralStart))
	}
	writeU16(&buf, 0)
	return buf.Bytes(), true
}

func writeU16(buf *bytes.Buffer, v uint16) {
	buf.WriteByte(byte(v))
	buf.WriteByte(byte(v >> 8))
}

func writeU32(buf *bytes.Buffer, v uint32) {
	writeU16(buf, uint16(v))
	writeU16(buf, uint16(v>>16))
}

func writeU64(buf *bytes.Buffer, v uint64) {
	writeU32(buf, uint32(v))
	writeU32(buf, uint32(v>>32))
}

// Cache file for one payload zip, or "" when caching is not
// possible. Keyed by content, never by name or time.
func payloadCachePath(zipPath string) string {
	f, err := os.Open(zipPath)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "aixfy", "payloads",
		hex.EncodeToString(h.Sum(nil))+"-v2.tar.xz")
}

func copyPayloadFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
