// Regression tests for the round-3 P2 build-pipeline findings
// (R3-P2-A1–A12, R3-P2-C16).
package commands

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"aixfy/pkg/config"
	"aixfy/pkg/resolver"
	"aixfy/pkg/services"
)

// A3: release must only remove the lock when it still holds our own
// content — if another process replaced it, the file must survive.
func TestBuildLockReleaseRemovesOnlyOwnLock(t *testing.T) {
	fs := lockTestFS(t)
	unlock, err := acquireBuildLock(fs)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	path := filepath.Join(fs.DotAIXFYDir(), buildLockFileName)
	other := fmt.Sprintf("%d\n%s\n", 999999, time.Now().UTC().Format(time.RFC3339))
	if err := os.WriteFile(path, []byte(other), 0644); err != nil {
		t.Fatalf("overwrite lock: %v", err)
	}
	unlock()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("release deleted a lock that was no longer ours: %v", err)
	}
	if string(got) != other {
		t.Fatalf("lock content changed by release: got %q, want %q", got, other)
	}
}

// A4: normalizeJar must strip setuid/setgid/sticky bits from entries.
func TestNormalizeJarStripsSetuidBits(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "in.jar")
	out := filepath.Join(dir, "out.jar")
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	hdr := &zip.FileHeader{
		Name:   "com/example/Foo.class",
		Method: zip.Deflate,
	}
	// setuid + 0644 in the Unix mode bits (file type 0100000).
	hdr.ExternalAttrs = uint32(0o104644|0o4000) << 16
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("class-bytes")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := normalizeJar(src, out); err != nil {
		t.Fatalf("normalizeJar: %v", err)
	}
	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	if len(zr.File) != 1 {
		t.Fatalf("got %d entries, want 1", len(zr.File))
	}
	if got := zr.File[0].ExternalAttrs & (0o7000 << 16); got != 0 {
		t.Errorf("setuid/setgid/sticky bits survived normalizeJar: %#o", got>>16)
	}
}

// A5: copyAarEntries must keep Stored entries Stored (with their
// Extra fields) and only re-deflate values-XML entries that changed.
func TestCopyAarEntriesPreservesStoredMethodAndExtra(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "lib.aar")
	dst := filepath.Join(dir, "out.aar")
	soBytes := bytes.Repeat([]byte{0x7f, 'E', 'L', 'F'}, 64)
	// Alignment extra (tag 0xa11e), as zipalign writes on .so entries.
	extra := []byte{0x1e, 0xa1, 0x04, 0x00, 0x00, 0x00, 0x00, 0x00}
	plainValues := `<?xml version="1.0" encoding="utf-8"?><resources><string name="a">b</string></resources>`
	idValues := `<?xml version="1.0" encoding="utf-8"?><resources><id name="foo"/></resources>`
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	writeEntry := func(name string, method uint16, ex []byte, data []byte) {
		t.Helper()
		h := &zip.FileHeader{Name: name, Method: method, Extra: ex}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	writeEntry("jni/arm64-v8a/libfoo.so", zip.Store, extra, soBytes)
	writeEntry("res/values/strings.xml", zip.Deflate, nil, []byte(plainValues))
	writeEntry("res/values/ids.xml", zip.Deflate, nil, []byte(idValues))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := copyAarEntries(src, dst, nil, nil); err != nil {
		t.Fatalf("copyAarEntries: %v", err)
	}
	zr, err := zip.OpenReader(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	byName := map[string]*zip.File{}
	for _, e := range zr.File {
		byName[e.Name] = e
	}
	readEntry := func(e *zip.File) []byte {
		t.Helper()
		rc, err := e.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		b, err := io.ReadAll(rc)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	so := byName["jni/arm64-v8a/libfoo.so"]
	if so == nil {
		t.Fatal("missing .so entry")
	}
	if so.Method != zip.Store {
		t.Errorf(".so method = %v, want Stored", so.Method)
	}
	if !bytes.Equal(so.Extra, extra) {
		t.Errorf(".so Extra = %x, want %x", so.Extra, extra)
	}
	if !bytes.Equal(readEntry(so), soBytes) {
		t.Errorf(".so bytes changed")
	}
	plain := byName["res/values/strings.xml"]
	if plain == nil {
		t.Fatal("missing strings.xml entry")
	}
	if !bytes.Equal(readEntry(plain), []byte(plainValues)) {
		t.Errorf("unchanged values XML was rewritten")
	}
	ids := byName["res/values/ids.xml"]
	if ids == nil {
		t.Fatal("missing ids.xml entry")
	}
	if ids.Method != zip.Deflate {
		t.Errorf("rewritten values XML method = %v, want Deflate", ids.Method)
	}
	got := readEntry(ids)
	if bytes.Contains(got, []byte("<id")) {
		t.Errorf("bare <id> survived: %s", got)
	}
	if !bytes.Contains(got, []byte(`type="id"`)) {
		t.Errorf("rewritten values XML lacks type=\"id\": %s", got)
	}
}

// A6: a missing res/ dir is normal (an AAR without resources), but an
// unreadable subdirectory must fail instead of yielding a partial
// rename table. The unreadable case cannot be exercised as root
// (permissions do not apply), so it is skipped there.
func TestCollectResDefsMissingResDirIsEmpty(t *testing.T) {
	dir := t.TempDir()
	defs, err := collectResDefs(dir)
	if err != nil {
		t.Fatalf("collectResDefs on an AAR without res/: %v", err)
	}
	if len(defs.defined) != 0 {
		t.Errorf("got %d definitions, want 0", len(defs.defined))
	}
}

func TestCollectResDefsUnreadableSubdirFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("unreadable dirs are still readable as root")
	}
	// chmod 000 is a no-op on Windows (no Unix permission bits):
	// the subdir stays readable, so the collect never fails.
	if runtime.GOOS == "windows" {
		t.Skip("chmod 000 does not make a directory unreadable on Windows")
	}
	dir := t.TempDir()
	sub := filepath.Join(dir, "res", "values")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "strings.xml"), []byte(`<resources><string name="a">b</string></resources>`), 0644); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(dir, "res", "drawable")
	if err := os.MkdirAll(locked, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "res"), 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Join(dir, "res"), 0755)
	if _, err := collectResDefs(dir); err == nil {
		t.Errorf("collectResDefs succeeded with an unreadable res/ dir")
	}
}

// A7: applyComponentOrder must leave no temp file behind after a
// successful reorder.
func TestApplyComponentOrderLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "components.json")
	orig := "[\n{\"name\": \"B\"},\n{\"name\": \"A\"}\n]\n"
	if err := os.WriteFile(path, []byte(orig), 0644); err != nil {
		t.Fatal(err)
	}
	if err := applyComponentOrder(path, []string{"A", "B"}, nil); err != nil {
		t.Fatalf("applyComponentOrder: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".components-order-") {
			t.Errorf("temp file left behind: %s", e.Name())
		}
	}
}

// A9: manifest keys must stay confined to the install root and the
// managed tool dirs.
func TestConfinedToolPath(t *testing.T) {
	root := "/opt/aixfy"
	ok := []string{"tools/a.jar", "compilers/kotlin-compiler/x.jar", "runtime/AndroidRuntime.jar"}
	for _, name := range ok {
		if _, err := confinedToolPath(root, name); err != nil {
			t.Errorf("confinedToolPath(%q) rejected: %v", name, err)
		}
	}
	bad := []string{
		"../evil.jar",
		"tools/../../evil.jar",
		"/abs/path.jar",
		"dependencies/x.jar", // user data, not a managed dir
		"cache/index.json",
		"icon.png",
		"appinventor/AndroidRuntime.jar", // old-layout name, not managed anymore
		"kotlin-compiler/lib/x.jar",      // old-layout name, not managed anymore
		"",
	}
	for _, name := range bad {
		if _, err := confinedToolPath(root, name); err == nil {
			t.Errorf("confinedToolPath(%q) accepted, want rejection", name)
		}
	}
}

func TestSelectToolChangesRejectsEscapingManifest(t *testing.T) {
	libRoot := t.TempDir()
	manifest := &toolsManifest{Version: "v1.1.0", Files: map[string]string{
		"tools/../evil.jar": sha256Hex([]byte("x")),
	}}
	if _, err := selectToolChanges(libRoot, manifest); err == nil {
		t.Errorf("selectToolChanges accepted a manifest key escaping the managed dirs")
	}
	manifest = &toolsManifest{Version: "v1.1.0", Files: map[string]string{
		"/etc/passwd": sha256Hex([]byte("x")),
	}}
	if _, err := selectToolChanges(libRoot, manifest); err == nil {
		t.Errorf("selectToolChanges accepted an absolute manifest key")
	}
}

// A9: a failed download must not leave a partial archive behind.
func TestDownloadFileRemovesPartialOnTruncation(t *testing.T) {
	// Advertise 100 bytes, deliver 10, then close: io.Copy fails
	// with unexpected EOF and the partial file must be removed.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("0123456789"))
	}))
	defer srv.Close()
	u := &UpgradeCommand{}
	dest := filepath.Join(t.TempDir(), "partial.zip")
	if err := u.downloadFile(srv.URL, dest, ""); err == nil {
		t.Fatalf("downloadFile succeeded on a truncated body")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Errorf("partial download left behind at %s", dest)
	}
}

// F7 (2026-11-24): archive downloads must not share the 30s API
// timeout. The tools zip is ~350 MB — with the API client's 30s
// total timeout the upgrade timed out on every normal connection
// and could never fetch the tools at all. The download client
// now has NO total timeout at all (even the old 30-minute cap
// killed a slow-but-moving archive): connect/header timeouts
// plus the no-byte stall watchdog bound it instead.
func TestDownloadFileUsesLongTimeoutClient(t *testing.T) {
	if httpDownloadClient.Timeout != 0 {
		t.Fatalf("httpDownloadClient timeout is %v, want 0 (no total-request cap; stall watchdog bounds silence)", httpDownloadClient.Timeout)
	}
	if upgradeDownloadStallTimeout <= 0 {
		t.Fatalf("upgradeDownloadStallTimeout is %v, want a positive stall bound", upgradeDownloadStallTimeout)
	}
	// Prove the wiring: a server that stalls 100ms before the body
	// must FAIL when the download client is swapped for a 1ms one
	// (so downloadFile really uses httpDownloadClient, not the
	// 30s API client) and SUCCEED with the real client.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(100 * time.Millisecond)
		w.Header().Set("Content-Length", "10")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("0123456789"))
	}))
	defer srv.Close()
	u := &UpgradeCommand{}
	old := httpDownloadClient
	httpDownloadClient = &http.Client{Timeout: time.Millisecond}
	defer func() { httpDownloadClient = old }()
	if err := u.downloadFile(srv.URL, filepath.Join(t.TempDir(), "slow.zip"), ""); err == nil {
		t.Fatalf("downloadFile succeeded with a 1ms download client — it is not using httpDownloadClient")
	}
	httpDownloadClient = old
	dest := filepath.Join(t.TempDir(), "slow-ok.zip")
	if err := u.downloadFile(srv.URL, dest, ""); err != nil {
		t.Fatalf("downloadFile failed with the real download client: %v", err)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "0123456789" {
		t.Fatalf("downloaded body = %q, err = %v, want 0123456789", got, err)
	}
}

// A12: two shipped AARs sharing a file name must not silently collide
// in planRepackage — the file-name lookup has to fail and point at
// the coordinate form.
func TestPlanRepackageAmbiguousFileName(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{
		fs:  fs,
		lgr: services.NewLogger(),
		shippedAarArts: []resolver.Artifact{
			{Coordinate: "com.foo:lib:1.0", ArtifactFile: "/repo-a/lib-1.0.aar"},
			{Coordinate: "com.bar:lib:1.0", ArtifactFile: "/repo-b/lib-1.0.aar"},
		},
	}
	cfg := &config.Config{RepackageAars: []string{"lib-1.0.aar"}}
	_, err = bc.planRepackage(cfg)
	if err == nil {
		t.Fatalf("planRepackage accepted an ambiguous file name")
	}
	if !strings.Contains(err.Error(), "more than one") || !strings.Contains(err.Error(), "group:artifact") {
		t.Errorf("unexpected error for ambiguous file name: %v", err)
	}
	// The coordinate form still disambiguates.
	cfg = &config.Config{RepackageAars: []string{"com.foo:lib"}}
	_, err = bc.planRepackage(cfg)
	if err == nil || !strings.Contains(err.Error(), "could not find the extracted AAR") {
		t.Errorf("coordinate lookup should reach the extracted-AAR check, got: %v", err)
	}
}

// FIMP-9: two shipped versions of one group:artifact must not let
// the later one silently win the coordinate lookup in
// planRepackage — the coordinate entry has to fail and point at
// the file name form.
func TestPlanRepackageAmbiguousCoordinate(t *testing.T) {
	dir := t.TempDir()
	fs, err := services.NewFileService(dir, services.NewLogger())
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}
	bc := &BuildCommand{
		fs:  fs,
		lgr: services.NewLogger(),
		shippedAarArts: []resolver.Artifact{
			{Coordinate: "com.foo:lib:1.0", ArtifactFile: "/repo-a/lib-1.0.aar"},
			{Coordinate: "com.foo:lib:2.0", ArtifactFile: "/repo-b/lib-2.0.aar"},
		},
	}
	cfg := &config.Config{RepackageAars: []string{"com.foo:lib"}}
	_, err = bc.planRepackage(cfg)
	if err == nil {
		t.Fatalf("planRepackage accepted an ambiguous group:artifact coordinate")
	}
	if !strings.Contains(err.Error(), "more than one") || !strings.Contains(err.Error(), "file name") {
		t.Errorf("unexpected error for ambiguous coordinate: %v", err)
	}
	for _, want := range []string{"com.foo:lib:1.0", "com.foo:lib:2.0"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("ambiguous-coordinate error should name both versions, missing %q in: %v", want, err)
		}
	}
	// The file-name form still disambiguates.
	cfg = &config.Config{RepackageAars: []string{"lib-1.0.aar"}}
	_, err = bc.planRepackage(cfg)
	if err == nil || !strings.Contains(err.Error(), "could not find the extracted AAR") {
		t.Errorf("file-name lookup should reach the extracted-AAR check, got: %v", err)
	}
}

// A5 follow-up: real Gradle-built AARs carry directory entries (META-INF/,
// res/, ...) whose Deflate stream is the 2-byte empty-stream marker
// (compress_size 2, file_size 0). The raw copy (CreateRaw + OpenRaw)
// handed those 2 bytes to a dirWriter and failed with
// "zip: write to directory", breaking every optimize_aars build
// (DepTest failed on androidx.activity:activity:1.6.0). Go's zip.Writer
// cannot produce such an entry (CreateHeader forces Store for directory
// names), so the fixture zip is written by hand below.
func TestCopyAarEntriesDeflatedDirectoryEntry(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "lib.aar")
	dst := filepath.Join(dir, "out.aar")
	soBytes := bytes.Repeat([]byte{0x7f, 'E', 'L', 'F'}, 64)
	extra := []byte{0x1e, 0xa1, 0x04, 0x00, 0x00, 0x00, 0x00, 0x00}
	plainValues := `<?xml version="1.0" encoding="utf-8"?><resources><string name="a">b</string></resources>`

	deflate := func(data []byte) []byte {
		var buf bytes.Buffer
		w, err := flate.NewWriter(&buf, flate.DefaultCompression)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	type rawEntry struct {
		name    string
		method  uint16
		extra   []byte
		extAttr uint32
		data    []byte // compressed bytes
		usize   uint32
	}
	entries := []rawEntry{
		{name: "META-INF/", method: zip.Deflate, extAttr: 0o40755 << 16, data: deflate(nil), usize: 0},
		{name: "res/values/strings.xml", method: zip.Deflate, extAttr: 0o100644 << 16, data: deflate([]byte(plainValues)), usize: uint32(len(plainValues))},
		{name: "jni/arm64-v8a/libfoo.so", method: zip.Store, extra: extra, extAttr: 0o100644 << 16, data: soBytes, usize: uint32(len(soBytes))},
	}
	var buf bytes.Buffer
	var central bytes.Buffer
	for _, e := range entries {
		offset := uint32(buf.Len())
		crc := crc32.ChecksumIEEE(nil)
		if e.usize > 0 {
			// CRC is over the uncompressed bytes: decompress the
			// deflated entries, take Stored bytes as-is.
			raw := e.data
			if e.method == zip.Deflate {
				r := flate.NewReader(bytes.NewReader(e.data))
				var err error
				raw, err = io.ReadAll(r)
				if err != nil {
					t.Fatal(err)
				}
				r.Close()
			}
			crc = crc32.ChecksumIEEE(raw)
		}
		hdr := make([]byte, 30)
		binary.LittleEndian.PutUint32(hdr[0:], 0x04034b50)
		binary.LittleEndian.PutUint16(hdr[4:], 20)
		binary.LittleEndian.PutUint16(hdr[8:], e.method)
		binary.LittleEndian.PutUint32(hdr[14:], crc)
		binary.LittleEndian.PutUint32(hdr[18:], uint32(len(e.data)))
		binary.LittleEndian.PutUint32(hdr[22:], e.usize)
		binary.LittleEndian.PutUint16(hdr[26:], uint16(len(e.name)))
		binary.LittleEndian.PutUint16(hdr[28:], uint16(len(e.extra)))
		buf.Write(hdr)
		buf.WriteString(e.name)
		buf.Write(e.extra)
		buf.Write(e.data)
		cent := make([]byte, 46)
		binary.LittleEndian.PutUint32(cent[0:], 0x02014b50)
		binary.LittleEndian.PutUint16(cent[4:], 3<<8|20)
		binary.LittleEndian.PutUint16(cent[6:], 20)
		binary.LittleEndian.PutUint16(cent[10:], e.method)
		binary.LittleEndian.PutUint32(cent[16:], crc)
		binary.LittleEndian.PutUint32(cent[20:], uint32(len(e.data)))
		binary.LittleEndian.PutUint32(cent[24:], e.usize)
		binary.LittleEndian.PutUint16(cent[28:], uint16(len(e.name)))
		binary.LittleEndian.PutUint16(cent[30:], uint16(len(e.extra)))
		binary.LittleEndian.PutUint32(cent[38:], e.extAttr)
		binary.LittleEndian.PutUint32(cent[42:], offset)
		central.Write(cent)
		central.WriteString(e.name)
		central.Write(e.extra)
	}
	cdOffset := uint32(buf.Len())
	buf.Write(central.Bytes())
	eocd := make([]byte, 22)
	binary.LittleEndian.PutUint32(eocd[0:], 0x06054b50)
	binary.LittleEndian.PutUint16(eocd[8:], uint16(len(entries)))
	binary.LittleEndian.PutUint16(eocd[10:], uint16(len(entries)))
	binary.LittleEndian.PutUint32(eocd[12:], uint32(central.Len()))
	binary.LittleEndian.PutUint32(eocd[16:], cdOffset)
	buf.Write(eocd)
	if err := os.WriteFile(src, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	// Sanity: the fixture really has a deflated directory entry with
	// a non-empty compressed stream, like a real AAR. Only the
	// non-emptiness is asserted: the exact compressed size of an
	// empty deflate stream varies by Go version (2 bytes on Go
	// 1.27, 5 on Go 1.26), so pinning it fails CI on the older
	// toolchain for no behavioural reason.
	zr0, err := zip.OpenReader(src)
	if err != nil {
		t.Fatal(err)
	}
	dirEntry := zr0.File[0]
	if dirEntry.Name != "META-INF/" || dirEntry.Method != zip.Deflate || dirEntry.CompressedSize64 == 0 {
		t.Fatalf("fixture dir entry = %s method %v csize %d, want META-INF/ Deflate non-empty",
			dirEntry.Name, dirEntry.Method, dirEntry.CompressedSize64)
	}
	zr0.Close()

	if err := copyAarEntries(src, dst, nil, nil); err != nil {
		t.Fatalf("copyAarEntries: %v", err)
	}
	zr, err := zip.OpenReader(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	byName := map[string]*zip.File{}
	for _, e := range zr.File {
		byName[e.Name] = e
	}
	if byName["META-INF/"] == nil {
		t.Errorf("directory entry META-INF/ lost")
	}
	so := byName["jni/arm64-v8a/libfoo.so"]
	if so == nil {
		t.Fatal("missing .so entry")
	}
	if so.Method != zip.Store || !bytes.Equal(so.Extra, extra) {
		t.Errorf(".so method/extra = %v %x, want Stored + alignment extra", so.Method, so.Extra)
	}
	plain := byName["res/values/strings.xml"]
	if plain == nil {
		t.Fatal("missing strings.xml entry")
	}
	rc, err := plain.Open()
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte(plainValues)) {
		t.Errorf("values XML changed: %s", got)
	}
}
