package blocks

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"strings"
)

// BlocksXML builds the Blockly XML for the chosen blocks of one
// component — the format App Inventor pastes into the Blocks editor
// with Ctrl+V.
//
// The blocks are generic (is_generic="true"): they carry no component
// instance, so they paste into any project, even one that does not have
// the component on screen yet. The mutation attributes match the ones
// App Inventor's own editor writes (see appinventor-sources,
// blocklyeditor/src/blocks/components.js, mutationToDom for
// component_event, component_method and component_set_get).
//
// blockType is one of "event", "method", "getter", "setter" or "all".
// It returns the XML document and the number of blocks in it.
func BlocksXML(comp ComponentMetadata, blockType string) (string, int) {
	var b strings.Builder
	b.WriteString("<xml xmlns=\"https://developers.google.com/blockly/xml\">\n")

	count := 0
	add := func(s string) {
		b.WriteString(s)
		b.WriteString("\n")
		count++
	}

	want := func(t string) bool {
		return blockType == "all" || blockType == t
	}

	if want("event") {
		for _, ev := range comp.Events {
			add(fmt.Sprintf(
				"<block type=\"component_event\"><mutation component_type=\"%s\" event_name=\"%s\" is_generic=\"true\"></mutation></block>",
				esc(comp.Name), esc(ev.Name)))
		}
	}
	if want("method") {
		for _, m := range comp.Methods {
			add(fmt.Sprintf(
				"<block type=\"component_method\"><mutation component_type=\"%s\" method_name=\"%s\" is_generic=\"true\"></mutation></block>",
				esc(comp.Name), esc(m.Name)))
		}
	}
	if want("getter") || want("setter") {
		for _, pr := range comp.BlockProperties {
			rw := strings.ToLower(pr.RW)
			if rw == "invisible" {
				continue
			}
			if want("getter") && (rw == "read-only" || rw == "read-write") {
				add(fmt.Sprintf(
					"<block type=\"component_set_get\"><mutation component_type=\"%s\" set_or_get=\"get\" property_name=\"%s\" is_generic=\"true\"></mutation></block>",
					esc(comp.Name), esc(pr.Name)))
			}
			if want("setter") && (rw == "write-only" || rw == "read-write") {
				add(fmt.Sprintf(
					"<block type=\"component_set_get\"><mutation component_type=\"%s\" set_or_get=\"set\" property_name=\"%s\" is_generic=\"true\"></mutation></block>",
					esc(comp.Name), esc(pr.Name)))
			}
		}
	}

	b.WriteString("</xml>\n")
	return b.String(), count
}

// esc escapes a value for use inside a double-quoted XML attribute.
func esc(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}
