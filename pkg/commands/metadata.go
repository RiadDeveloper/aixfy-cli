package commands

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
)

// appendToMetadataArrays appends values to an array field of every
// object in a metadata JSON file — components.json or
// component_build_infos.json, both top-level JSON arrays of
// per-component objects. A missing field is created; a value
// already present is not duplicated. An empty values list leaves
// the file untouched, byte for byte, so a project that does not
// use the feature builds byte-identically to before. The file is
// rewritten with 2-space indentation (the same shape the
// annotation processor writes); key order is Go's sorted order,
// which is valid JSON and read the same way by every consumer.
func appendToMetadataArrays(file, field string, values []string) error {
	if len(values) == 0 {
		return nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("unable to read %s: %v", file, err)
	}
	var arr []map[string]interface{}
	if err := json.Unmarshal(data, &arr); err != nil {
		return fmt.Errorf("unable to parse %s: %v", file, err)
	}
	for i := range arr {
		cur, _ := arr[i][field].([]interface{})
		have := make(map[string]bool, len(cur))
		for _, v := range cur {
			if s, ok := v.(string); ok {
				have[s] = true
			}
		}
		for _, v := range values {
			if !have[v] {
				cur = append(cur, v)
				have[v] = true
			}
		}
		arr[i][field] = cur
	}
	out, err := marshalMetadataJSON(arr)
	if err != nil {
		return fmt.Errorf("unable to write %s: %v", file, err)
	}
	return os.WriteFile(file, out, 0644)
}

// marshalMetadataJSON renders the metadata array with 2-space
// indentation, like the annotation processor's serializeJson —
// including NOT escaping `<`, `>` and `&`: Go's default JSON
// escaping would turn the XML contents of an "xmls" string into
// \u003c...\u003e, which parses back to the same string but no
// longer looks like the file the processor writes.
func marshalMetadataJSON(arr []map[string]interface{}) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(arr); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
