package commands

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"strings"
)

// Pure-Go zipalign: 4-byte alignment of every entry's data start,
// 16 KB for stored .so files.
//
// Android's zipalign aligns every entry's data start to a 4-byte
// boundary so the system can mmap uncompressed entries (native
// libraries, and here the bundled zips/jar shipped as assets)
// straight from the APK. Since Android 15, uncompressed native
// libraries must ALSO be page-aligned (16 KB) inside the APK, or
// the system cannot load them on 16 KB-page devices — the app
// targets SDK 36, so the .so gets the 16 KB treatment (the
// platform tool's `-P 16`). The platform tool is not available
// everywhere the CLI runs — on the phone there is no SDK
// build-tools at all — so the app packager aligns with this
// instead of shelling out, and the result is deterministic on
// every OS: same input bytes, same output bytes.
//
// How it works: each entry is re-written with archive/zip's
// CreateRaw (compressed bytes, CRC and sizes known up front),
// its extra field padded (one 0xA11E field, the id zipalign
// itself uses) so the data starts on a 4-byte boundary. Entry
// order, names, methods, comments, attributes and contents are
// preserved; only the extra-field padding and the compression
// of deflated entries change (Go's flate output, still a valid
// zip — apksigner signs after this step, so nothing downstream
// depends on the original compressed bytes).
//
// CreateRaw (not CreateHeader) is load-bearing here: the
// streaming writer buffers deflated output and writes a data
// descriptor on close, so an offset sampled before the next
// CreateHeader call is stale by the unflushed bytes. A raw entry
// writes straight through with no descriptor (flag bit 3 is
// cleared below) and nothing pending.
//
// The offset is tracked LOGICALLY, not by counting bytes on the
// output: Go 1.27's zip.Writer buffers through a bufio.Writer,
// so a counting wrapper only sees bytes in 4 KB flushes. With
// CreateRaw each entry contributes exactly 30 + len(name) +
// len(extra) + compressedSize bytes — header, then data, nothing
// else — so the running offset below is the real local-header
// start of the next entry.
//
// The padding math has one more trap: Go's zip Writer appends a
// 9-byte extended-timestamp extra field whenever FileHeader.
// Modified is set, which would move the data start after the
// padding was computed. The output headers therefore leave
// Modified zero and carry the original MS-DOS date/time in the
// raw ModifiedDate/ModifiedTime fields instead — same
// timestamp, no appended field, and the computed offset is the
// real one.
//
// Limit: entries over 4 GB are not supported (Go would add a
// zip64 extra field to the local header, moving the data start
// after the padding was computed). APKs are nowhere near that
// size; such an entry fails loudly instead of aligning wrong.

// zipAlignPaddingTag is the extra-field id used for alignment
// padding (the same id the platform zipalign uses).
const zipAlignPaddingTag = 0xA11E

// zipAlignFile rewrites inPath as outPath with every entry's data
// start 4-byte aligned. The input file is left untouched.
func zipAlignFile(inPath, outPath string) error {
	in, err := os.Open(inPath)
	if err != nil {
		return fmt.Errorf("cannot open %s for zipalign: %v", inPath, err)
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return fmt.Errorf("cannot stat %s for zipalign: %v", inPath, err)
	}
	out, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("cannot create %s for zipalign: %v", outPath, err)
	}
	if err := zipAlign(in, fi.Size(), out); err != nil {
		out.Close()
		_ = os.Remove(outPath)
		return err
	}
	return out.Close()
}

// zipAlign rewrites a zip from in (size bytes) to out with every
// entry's data start on a 4-byte boundary (16 KB for stored .so
// files, which Android 15+ requires page-aligned in the APK).
func zipAlign(in io.ReaderAt, size int64, out io.Writer) error {
	zr, err := zip.NewReader(in, size)
	if err != nil {
		return fmt.Errorf("cannot read the zip for zipalign: %v", err)
	}
	zw := zip.NewWriter(out)
	if zr.Comment != "" {
		zw.SetComment(zr.Comment)
	}
	// offset is the local-header start of the next entry, tracked
	// logically (see the note above): each raw entry contributes
	// exactly its header plus its compressed data.
	var offset int64
	for _, entry := range zr.File {
		var err error
		offset, err = zipAlignEntry(zw, offset, entry)
		if err != nil {
			zw.Close()
			return err
		}
	}
	if err := zw.Close(); err != nil {
		return fmt.Errorf("cannot finish the aligned zip: %v", err)
	}
	return nil
}

// zipAlignEntry copies one entry into the aligned output, padding
// its extra field so its data starts on a 4-byte boundary, and
// returns the local-header start of the next entry. offset is the
// local-header start of this entry (tracked logically by the
// caller, not counted on the output — see zipAlign).
//
// Stored entries stream through twice (once for the CRC, once
// for the write) instead of buffering: the bundled asset zips
// are large, and their compressed bytes are their raw bytes.
// Deflated entries are small (dex, manifest, resources), so
// they are compressed into memory with flate.
func zipAlignEntry(zw *zip.Writer, offset int64, entry *zip.File) (int64, error) {
	method := entry.Method
	if entry.FileInfo().IsDir() {
		method = zip.Store
	} else if method != zip.Store && method != zip.Deflate {
		return 0, fmt.Errorf("cannot zipalign %q: compression method %d is not Store or Deflate", entry.Name, method)
	}
	var crc uint32
	var uncompressedSize int64
	var compData []byte // deflated entries only; stored entries stream
	if entry.FileInfo().IsDir() {
		crc, uncompressedSize = 0, 0
	} else if method == zip.Store {
		rc, err := entry.Open()
		if err != nil {
			return 0, fmt.Errorf("cannot read %q for zipalign: %v", entry.Name, err)
		}
		h := crc32.NewIEEE()
		n, err := io.Copy(h, rc)
		rc.Close()
		if err != nil {
			return 0, fmt.Errorf("cannot read %q for zipalign: %v", entry.Name, err)
		}
		crc, uncompressedSize = h.Sum32(), n
	} else {
		rc, err := entry.Open()
		if err != nil {
			return 0, fmt.Errorf("cannot read %q for zipalign: %v", entry.Name, err)
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			return 0, fmt.Errorf("cannot read %q for zipalign: %v", entry.Name, err)
		}
		crc, uncompressedSize = crc32.ChecksumIEEE(data), int64(len(data))
		var buf bytes.Buffer
		fw, err := flate.NewWriter(&buf, flate.DefaultCompression)
		if err != nil {
			return 0, fmt.Errorf("cannot compress %q for zipalign: %v", entry.Name, err)
		}
		if _, err := fw.Write(data); err != nil {
			return 0, fmt.Errorf("cannot compress %q for zipalign: %v", entry.Name, err)
		}
		if err := fw.Close(); err != nil {
			return 0, fmt.Errorf("cannot compress %q for zipalign: %v", entry.Name, err)
		}
		compData = buf.Bytes()
	}
	compressedSize := uncompressedSize
	if compData != nil {
		compressedSize = int64(len(compData))
	}
	if uncompressedSize > 0xffffffff || compressedSize > 0xffffffff {
		return 0, fmt.Errorf("cannot zipalign %q: entry is over 4 GB", entry.Name)
	}
	// The local header starts at offset: the caller tracks it
	// logically, and a raw entry contributes exactly its header
	// plus its compressed data — no buffering, no descriptor.
	headerStart := offset
	// Data starts after the 30-byte local header plus the name
	// plus the extra field. Pad the extra field so that lands on
	// the entry's boundary: 4 bytes for everything, 16 KB for a
	// stored .so. Android 15+ (the app targets SDK 36) requires
	// uncompressed native libraries page-aligned inside the APK,
	// or the system cannot mmap them on 16 KB-page devices — the
	// platform tool's `-P 16` does exactly this, and its check
	// (`zipalign -c -P 16`) is what verifyPackageApk runs.
	// The padding field itself is 4 bytes of header plus the
	// payload, so the payload is sized against the data start
	// WITH the 4 header bytes included — sizing it against the
	// bare sum is off by 4 (harmless mod 4, fatal mod 16384).
	alignment := int64(4)
	if method == zip.Store && strings.HasSuffix(entry.Name, ".so") {
		alignment = 16384
	}
	baseExtra := entry.Extra
	dataStart := headerStart + 30 + int64(len(entry.Name)) + int64(len(baseExtra))
	extra := baseExtra
	if dataStart%alignment != 0 {
		need := (alignment - (dataStart+4)%alignment) % alignment
		if int64(len(baseExtra))+4+need > 0xffff {
			return 0, fmt.Errorf("cannot zipalign %q: the extra field would exceed 64 KB", entry.Name)
		}
		pad := make([]byte, 4+need)
		binary.LittleEndian.PutUint16(pad[0:2], zipAlignPaddingTag)
		binary.LittleEndian.PutUint16(pad[2:4], uint16(need))
		extra = append(append([]byte{}, baseExtra...), pad...)
	}
	hdr := &zip.FileHeader{
		Name:           entry.Name,
		Method:         method,
		Comment:        entry.Comment,
		NonUTF8:        entry.NonUTF8,
		CreatorVersion: entry.CreatorVersion,
		ReaderVersion:  entry.ReaderVersion,
		ExternalAttrs:  entry.ExternalAttrs,
		// Modified is left zero on purpose: the Writer appends
		// a 9-byte timestamp extra field when it is set, which
		// would move the data start after the padding above
		// was computed. The raw MS-DOS fields carry the same
		// timestamp without that.
		ModifiedDate:       entry.ModifiedDate,
		ModifiedTime:       entry.ModifiedTime,
		Extra:              extra,
		CRC32:              crc,
		CompressedSize64:   uint64(compressedSize),
		UncompressedSize64: uint64(uncompressedSize),
		// The data-descriptor flag (bit 3) must be clear:
		// sizes are known up front, and a descriptor written
		// on close would land between this entry and the next
		// header, breaking the next entry's offset math.
		// Every other flag bit is copied from the input.
		Flags: entry.Flags &^ 0x8,
	}
	w, err := zw.CreateRaw(hdr)
	if err != nil {
		return 0, fmt.Errorf("cannot write %q to the aligned zip: %v", entry.Name, err)
	}
	// Next entry's local-header start: this header plus this data.
	nextOffset := offset + 30 + int64(len(entry.Name)) + int64(len(extra)) + compressedSize
	if entry.FileInfo().IsDir() {
		return nextOffset, nil
	}
	if compData != nil {
		if _, err := w.Write(compData); err != nil {
			return 0, fmt.Errorf("cannot copy %q to the aligned zip: %v", entry.Name, err)
		}
		return nextOffset, nil
	}
	rc, err := entry.Open()
	if err != nil {
		return 0, fmt.Errorf("cannot read %q for zipalign: %v", entry.Name, err)
	}
	defer rc.Close()
	if _, err := io.Copy(w, rc); err != nil {
		return 0, fmt.Errorf("cannot copy %q to the aligned zip: %v", entry.Name, err)
	}
	return nextOffset, nil
}
