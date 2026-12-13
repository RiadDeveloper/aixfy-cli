package commands

import (
	"archive/zip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestInstallShZipEntriesRefusedBeforeExtract: check_zip_entries
// must refuse symlink, absolute and parent-directory entries
// BEFORE unzip runs (a symlink entry plus a later entry under
// the link writes outside the stage during extraction, before
// the post-extraction check_stage_symlinks ever runs), and both
// archives must be checked before their unzip call sites.
func TestInstallShZipEntriesRefusedBeforeExtract(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only")
	}
	if _, err := exec.LookPath("unzip"); err != nil {
		t.Skip("unzip not on PATH")
	}
	fn := installShGuardFunc(t, "check_zip_entries")
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	sh, err := os.ReadFile(filepath.Join(repoRoot, "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shText := string(sh)
	for _, pair := range [][2]string{
		{`check_zip_entries "$STAGE/$ARCHIVE"`, `unzip -q -o "$STAGE/$ARCHIVE"`},
		{`check_zip_entries "$STAGE/$TOOLS_ARCHIVE"`, `unzip -q -o "$STAGE/$TOOLS_ARCHIVE"`},
	} {
		check, unzip := strings.Index(shText, pair[0]), strings.Index(shText, pair[1])
		if check < 0 || unzip < 0 || check > unzip {
			t.Errorf("install.sh must call %s before %s", pair[0], pair[1])
		}
	}
	// The token must not ride in curl argv (visible in ps).
	if strings.Contains(shText, `-H "Authorization: token $`) {
		t.Error("install.sh passes the token in curl argv; it must go through the -K config descriptor")
	}
	if !strings.Contains(shText, "curl -K <(") {
		t.Error("install.sh curl_github must pass the Authorization header via curl -K <(...)")
	}

	writeZip := func(entries map[string]os.FileMode) string {
		path := filepath.Join(t.TempDir(), "a.zip")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		for name, mode := range entries {
			hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
			hdr.SetMode(mode)
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}
	runGuard := func(zipPath string) (string, error) {
		script := fn + "\ncheck_zip_entries " + strconv.Quote(zipPath) + " a.zip\n"
		out, err := exec.Command("bash", "-c", script).CombinedOutput()
		return string(out), err
	}

	clean := writeZip(map[string]os.FileMode{"aixfy": 0o755, "tools/x.jar": 0o644})
	if out, err := runGuard(clean); err != nil {
		t.Fatalf("guard refused a clean archive: %v\n%s", err, out)
	}
	for name, entries := range map[string]map[string]os.FileMode{
		"symlink":   {"link": os.ModeSymlink | 0o777, "ok.txt": 0o644},
		"parent":    {"../evil.txt": 0o644},
		"nested ..": {"a/../../evil.txt": 0o644},
		"absolute":  {"/evil.txt": 0o644},
		"backslash": {`..\evil.txt`: 0o644},
		"drive":     {"C:/evil.txt": 0o644},
		"fifo":      {"pipe": os.ModeNamedPipe | 0o644},
	} {
		out, err := runGuard(writeZip(entries))
		if err == nil {
			t.Errorf("guard accepted a %s entry:\n%s", name, out)
		}
	}
}

// TestInstallShPathLineQuoting: an install dir carrying a quote
// and a command substitution must land in the rc file
// single-quoted and inert -- sourcing the rc file puts the
// literal dir on PATH and runs nothing. A colon dir gets no
// PATH line at all (PATH cannot represent it as one entry).
func TestInstallShPathLineQuoting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh installs on Linux and macOS only")
	}
	home := t.TempDir()
	dist := fakeDist(t)
	pwned := filepath.Join(home, "pwned")
	installDir := filepath.Join(home, "a'b$(touch pwned)")
	out, err := runInstallShDir(t, home, dist, installDir, "-y")
	if err != nil {
		t.Fatalf("install into quoted dir failed: %v\n%s", err, out)
	}
	rcFile := installerRCFile(runtime.GOOS, home)
	rcData, err := os.ReadFile(rcFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rcData), "export PATH=\"$HOME\"'") {
		t.Errorf("rc file has no single-quoted $HOME-form PATH line:\n%s", rcData)
	}
	// Source the rc file in a fresh bash: PATH must gain the
	// literal dir and the substitution must not run.
	cmd := exec.Command("bash", "-c", `. "$1"; printf '%s' "$PATH"`, "bash", rcFile)
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
	pathOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("sourcing rc file failed: %v\n%s", err, pathOut)
	}
	if !strings.Contains(string(pathOut), installDir+":") {
		t.Errorf("sourced PATH %q does not start with the literal install dir %q", pathOut, installDir)
	}
	if _, err := os.Stat(pwned); !os.IsNotExist(err) {
		t.Errorf("rc PATH line executed the command substitution in the dir name (pwned exists)")
	}
	// Uninstall's matcher must recognise the line just written.
	setTestHome(t, home)
	for _, line := range strings.Split(string(rcData), "\n") {
		if strings.HasPrefix(line, "export PATH=") && !installerPathLine(line, installDir) {
			t.Errorf("installerPathLine does not recognise the written line %q for dir %q", line, installDir)
		}
	}

	// Colon dir: install succeeds, PATH setup refused loudly,
	// no PATH block written.
	home2 := t.TempDir()
	colonDir := filepath.Join(home2, "a:b")
	out, err = runInstallShDir(t, home2, dist, colonDir, "-y")
	if err != nil {
		t.Fatalf("install into colon dir failed: %v\n%s", err, out)
	}
	if !strings.Contains(out, "skipping PATH setup") {
		t.Errorf("colon dir install did not warn about PATH setup:\n%s", out)
	}
	if n := countPathBlocks(t, installerRCFile(runtime.GOOS, home2)); n != 0 {
		t.Errorf("colon dir install wrote %d PATH blocks, want 0", n)
	}
}
