package jarsecurity

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The verify memo: repeat resolves of the same jar file against
// the same manifest entry must not re-hash the whole jar —
// success and failure verdicts alike. jarHashCount is the
// proof: exactly one hash across repeated VerifyJar calls.
// (No test in this package runs parallel, so the process-wide
// counter delta is attributable to this test.)
func TestVerifyJarMemoizesSuccessAndFailure(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", true)
	jarPath := filepath.Join(root, "tools", "aixfy-processor.jar")

	before := jarHashCount.Load()
	for i := 0; i < 3; i++ {
		if err := VerifyJar(root, jarPath); err != nil {
			t.Fatalf("verify %d: %v", i, err)
		}
	}
	if got := jarHashCount.Load() - before; got != 1 {
		t.Errorf("3 verifies of one unchanged jar hashed %d times, want 1 (memo)", got)
	}

	// Tamper with same-size content and a bumped mtime: the
	// memo must not replay the success verdict.
	if err := os.WriteFile(jarPath, []byte("processor-BYTES"), 0644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Now().Add(time.Hour)
	if err := os.Chtimes(jarPath, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	before = jarHashCount.Load()
	for i := 0; i < 3; i++ {
		err := VerifyJar(root, jarPath)
		if err == nil || !strings.Contains(err.Error(), "hash") {
			t.Fatalf("tampered verify %d error = %v, want a hash error", i, err)
		}
		if !strings.Contains(err.Error(), jarPath) {
			t.Fatalf("tampered verify %d error does not name the jar: %v", i, err)
		}
	}
	if got := jarHashCount.Load() - before; got != 1 {
		t.Errorf("3 verifies of one tampered jar hashed %d times, want 1 (failure memoized too)", got)
	}

	// Restoring the original bytes (new mtime) re-hashes and
	// verifies again — the failure verdict does not stick to
	// different file content.
	if err := os.WriteFile(jarPath, []byte("processor-bytes"), 0644); err != nil {
		t.Fatal(err)
	}
	mtime = mtime.Add(time.Hour)
	if err := os.Chtimes(jarPath, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	before = jarHashCount.Load()
	if err := VerifyJar(root, jarPath); err != nil {
		t.Fatalf("restored jar did not verify: %v", err)
	}
	if got := jarHashCount.Load() - before; got != 1 {
		t.Errorf("restored jar hashed %d times, want 1 (mtime change invalidates the memo)", got)
	}
}

// The unsigned-manifest verdict (hash matches, no .sig) is
// memoized as itself — never upgraded to a plain success and
// never re-hashed on repeat resolves.
func TestVerifyJarMemoizesUnsignedVerdict(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", false)
	jarPath := filepath.Join(root, "tools", "aixfy-processor.jar")

	before := jarHashCount.Load()
	for i := 0; i < 2; i++ {
		if err := VerifyJar(root, jarPath); !errors.Is(err, ErrNoManifestSignature) {
			t.Fatalf("verify %d error = %v, want ErrNoManifestSignature", i, err)
		}
	}
	if got := jarHashCount.Load() - before; got != 1 {
		t.Errorf("2 unsigned verifies hashed %d times, want 1 (memo)", got)
	}
}

// Concurrent resolves of the same jar are safe (run with
// -race): every caller gets the same verdict. Duplicate
// hashing under a cold race is allowed; a wrong verdict or a
// data race is not.
func TestVerifyJarMemoConcurrent(t *testing.T) {
	root, _ := testInstallRoot(t, "tools/aixfy-processor.jar", "processor-bytes", true)
	jarPath := filepath.Join(root, "tools", "aixfy-processor.jar")

	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- VerifyJar(root, jarPath)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("concurrent verify: %v", err)
		}
	}
	// Once warm, further verifies hash nothing.
	before := jarHashCount.Load()
	if err := VerifyJar(root, jarPath); err != nil {
		t.Fatal(err)
	}
	if got := jarHashCount.Load() - before; got != 0 {
		t.Errorf("warm-memo verify hashed %d times, want 0", got)
	}
}
