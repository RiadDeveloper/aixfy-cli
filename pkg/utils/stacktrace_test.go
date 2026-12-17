package utils

import "testing"

// Stack-frame detection is strict: real frames fold, cause lines
// and ordinary sentences that merely start with "at" do not.
func TestIsStackTraceLine(t *testing.T) {
	frames := []string{
		"\tat org.gradle.api.internal.TaskInternal.execute(TaskInternal.java:123)",
		"    at com.example.Foo.bar(Foo.kt:12)",
		"at java.base/java.lang.Thread.run(Thread.java:840)",
		"\tat com.example.Foo.bar$lambda$0(Foo.java:9)",
		"\tat com.example.Foo.bar(Native Method)",
		"... 27 more",
	}
	for _, line := range frames {
		if !IsStackTraceLine(line) {
			t.Errorf("IsStackTraceLine(%q) = false, want frame", line)
		}
	}
	notFrames := []string{
		"Caused by: java.io.IOException: /data/data/com.termux/files/usr/tmp does not exist",
		"java.lang.IllegalStateException: boom",
		"at home (something happened)",
		"at 3.5 (approx) seconds",
		"* What went wrong:",
		"> Could not resolve com.google.android.gms:play-services-ads:25.5.0.",
		"FAILURE: Build failed with an exception.",
		"",
	}
	for _, line := range notFrames {
		if IsStackTraceLine(line) {
			t.Errorf("IsStackTraceLine(%q) = true, want not a frame", line)
		}
	}
}

func TestStripStackTraceLinesKeepsCause(t *testing.T) {
	in := "FAILURE: Build failed\nCaused by: java.io.IOException: tmp missing\n\tat a.b.C.d(C.java:1)\n\tat a.b.E.f(E.java:2)\n... 5 more\nBUILD FAILED"
	got, dropped := StripStackTraceLines(in)
	if dropped != 3 {
		t.Fatalf("dropped = %d, want 3", dropped)
	}
	want := "FAILURE: Build failed\nCaused by: java.io.IOException: tmp missing\nBUILD FAILED"
	if got != want {
		t.Fatalf("stripped = %q, want %q", got, want)
	}
}
