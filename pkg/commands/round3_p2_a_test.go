// Regression tests for the round-3 P2 build-pipeline findings
// (R3-P2-A1–A12, R3-P2-C16).
package commands

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	if err := copyAarEntries(src, dst, nil); err != nil {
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
	root := "/opt/aixfy/lib"
	ok := []string{"tools/a.jar", "kotlin-compiler/lib/x.jar", "appinventor/AndroidRuntime.jar"}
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
