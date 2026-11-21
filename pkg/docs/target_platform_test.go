package docs

import (
	"strings"
	"testing"
)

// target_platform (decision round 2026-11-21, §9e): the docs are
// written for one builder. The per-block images embedded inline come
// from that builder's renders, its combined image is listed first,
// and the header names it. Block images are still rendered for all
// four builders, so the other builders' combined images stay linked.
func TestGenerateTargetPlatformKodular(t *testing.T) {
	doc := genFixDocsPlatform(t, fixCompsJSON, "kodular")
	for _, want := range []string{
		"blocks/kodular/PropTest/Method/SumAll.png",
		"blocks/kodular/PropTest/Event/Done.png",
		"blocks/kodular/PropTest/Getter/Text.png",
		"blocks/kodular/PropTest/Designer/Text.png",
		"**PropTest** extension, developed by Test for Kodular.",
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("kodular docs missing %q", want)
		}
	}
	if strings.Contains(doc, "blocks/appinventor/PropTest/Method/SumAll.png") {
		t.Errorf("kodular docs must not embed the appinventor method image")
	}
	// The combined-images line lists Kodular first, the others after.
	idx := strings.Index(doc, "All blocks in one image")
	if idx == -1 {
		t.Fatalf("combined-images line missing")
	}
	line := doc[idx:]
	if !strings.HasPrefix(line, "All blocks in one image — [Kodular](blocks/kodular/PropTest/blocks.png)") {
		t.Errorf("combined-images line must start with the Kodular link, got: %s", line[:120])
	}
	for _, want := range []string{
		"[MIT App Inventor](blocks/appinventor/PropTest/blocks.png)",
		"[Niotron](blocks/niotron/PropTest/blocks.png)",
		"[Android Builder](blocks/androidbuilder/PropTest/blocks.png)",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("combined-images line must still link %s", want)
		}
	}
}

func TestGenerateTargetPlatformDefault(t *testing.T) {
	// "" means appinventor: the docs keep the old links.
	doc := genFixDocsPlatform(t, fixCompsJSON, "")
	if !strings.Contains(doc, "blocks/appinventor/PropTest/Method/SumAll.png") {
		t.Errorf("default docs must embed the appinventor method image")
	}
	if !strings.Contains(doc, "**PropTest** extension, developed by Test for MIT App Inventor.") {
		t.Errorf("default docs header must name MIT App Inventor")
	}
}

func TestGenerateTargetPlatformUnknownFails(t *testing.T) {
	if _, err := genFixDocsErr(t, fixCompsJSON, "thunkable"); err == nil {
		t.Fatalf("unknown target_platform must fail loudly")
	} else if !strings.Contains(err.Error(), "thunkable") {
		t.Errorf("error must name the bad platform, got: %v", err)
	}
}
