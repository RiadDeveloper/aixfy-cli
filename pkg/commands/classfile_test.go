package commands

import (
	"os"
	"testing"
)

// classUsesMethodHandleInvoke, pinned against real Guava classes:
// ChecksumHashFunction$ChecksumMethodHandles calls invokeExact (the
// class D8 chokes on below API 26), Preconditions does not.
func TestClassUsesMethodHandleInvoke(t *testing.T) {
	invokeData, err := os.ReadFile("testdata/methodhandle_invoke.class")
	if err != nil {
		t.Fatal(err)
	}
	if !classUsesMethodHandleInvoke(invokeData) {
		t.Error("methodhandle_invoke.class (Guava ChecksumMethodHandles, calls invokeExact) not detected")
	}

	cleanData, err := os.ReadFile("testdata/methodhandle_clean.class")
	if err != nil {
		t.Fatal(err)
	}
	if classUsesMethodHandleInvoke(cleanData) {
		t.Error("methodhandle_clean.class (Guava Preconditions) falsely flagged")
	}

	// Malformed input must never drop a class: keep it and let D8
	// report it loudly, as today.
	for _, bad := range [][]byte{
		nil,
		{},
		{0xCA, 0xFE, 0xBA, 0xBE},
		{0xCA, 0xFE, 0xBA, 0xBE, 0, 0, 0, 52, 0, 99, 1, 0, 5, 'h', 'e'},
		[]byte("not a class file at all, just text"),
	} {
		if classUsesMethodHandleInvoke(bad) {
			t.Errorf("malformed input %v falsely flagged", bad[:min(len(bad), 8)])
		}
	}
}
