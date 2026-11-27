package utils

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// D-P2-23: ScaffoldConfigs interpolated names and paths into its XML
// templates raw, so a name like `My<Ext>&"Test` or a jar path with
// `&` in it produced malformed XML that IntelliJ/Eclipse could not
// read (and that could break out of an attribute). Every
// interpolated value is now XML-escaped, and the files must parse
// and round-trip to the original values.
func TestDP2_23_ScaffoldConfigsEscapesXml(t *testing.T) {
	projectDir := t.TempDir()
	name := "My<Ext>&\"Test"
	inJar := filepath.Join(projectDir, "deps", "a&b.jar")
	inSrc := filepath.Join(projectDir, "deps", "a&b-sources.jar")
	if err := os.MkdirAll(filepath.Dir(inJar), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inJar, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inSrc, []byte("fake"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := ScaffoldConfigs(projectDir, name, []string{"me"}, "1.0", 7, false,
		nil, nil, []string{inJar}, []string{inSrc}, nil, nil, nil, nil, ""); err != nil {
		t.Fatalf("ScaffoldConfigs: %v", err)
	}

	paramName := ToParamCase(name)
	files := map[string]string{
		".project":                          "",
		".idea/modules.xml":                 "",
		".idea/libraries/provided-deps.xml": "",
		".classpath":                        "",
	}
	for rel := range files {
		data, err := os.ReadFile(filepath.Join(projectDir, rel))
		if err != nil {
			t.Fatal(err)
		}
		files[rel] = string(data)
		// The file must be well-formed XML: parse it strictly.
		attrs, texts, err := decodeXmlValues(t, data)
		if err != nil {
			t.Fatalf("%s is not well-formed XML: %v\n%s", rel, err, data)
		}
		_ = attrs
		_ = texts
	}

	// No raw special survives: a bare `&` or `<` from the name or
	// the jar path would mean the value was interpolated unescaped.
	for rel, data := range files {
		if strings.Contains(data, "a&b.jar") {
			t.Errorf("%s interpolates the jar path unescaped:\n%s", rel, data)
		}
		if strings.Contains(data, "my<-ext") {
			t.Errorf("%s interpolates the project name unescaped:\n%s", rel, data)
		}
	}

	// Values round-trip through the parser.
	_, projectTexts, err := decodeXmlValues(t, []byte(files[".project"]))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, text := range projectTexts {
		if text == paramName {
			found = true
		}
	}
	if !found {
		t.Errorf(".project <name> did not round-trip to %q, texts: %q", paramName, projectTexts)
	}

	modulesAttrs, _, err := decodeXmlValues(t, []byte(files[".idea/modules.xml"]))
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, v := range modulesAttrs {
		if strings.Contains(v, paramName+".iml") {
			found = true
		}
	}
	if !found {
		t.Errorf("modules.xml has no module entry for %q, attrs: %q", paramName+".iml", modulesAttrs)
	}

	depsAttrs, _, err := decodeXmlValues(t, []byte(files[".idea/libraries/provided-deps.xml"]))
	if err != nil {
		t.Fatal(err)
	}
	wantJarURL := "jar://" + filepath.ToSlash(inJar) + "!/"
	found = false
	for _, v := range depsAttrs {
		if v == wantJarURL {
			found = true
		}
	}
	if !found {
		t.Errorf("provided-deps.xml has no root url %q, attrs: %q", wantJarURL, depsAttrs)
	}

	classAttrs, _, err := decodeXmlValues(t, []byte(files[".classpath"]))
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, v := range classAttrs {
		if v == "deps/a&b.jar" {
			found = true
		}
	}
	if !found {
		t.Errorf(".classpath has no lib path %q, attrs: %q", "deps/a&b.jar", classAttrs)
	}
}

// decodeXmlValues parses data strictly and returns every attribute
// value and every non-blank character-data chunk.
func decodeXmlValues(t *testing.T, data []byte) ([]string, []string, error) {
	t.Helper()
	var attrs, texts []string
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return attrs, texts, nil
			}
			return nil, nil, err
		}
		switch v := tok.(type) {
		case xml.StartElement:
			for _, a := range v.Attr {
				attrs = append(attrs, a.Value)
			}
		case xml.CharData:
			if s := strings.TrimSpace(string(v)); s != "" {
				texts = append(texts, s)
			}
		}
	}
}
