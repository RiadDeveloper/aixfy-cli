package commands

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Resource definitions of one AAR — the (type, name) pairs the AAR
// defines, collected the way Rush does it (see the round-6 AAR rename
// design, §2.4). The rename table is built from these: every defined
// name becomes <prefix><name>, anything not defined is left alone.

// resDef is one (type, name) resource definition.
type resDef struct {
	typ  string
	name string
}

// resourceDefs holds everything collected from one AAR.
type resourceDefs struct {
	defined    map[resDef]bool     // every (type, name) the AAR defines
	styleables map[string][]string // styleable name -> its attr names
}

// fileResourceTypes are the res/<dir> base types whose file names
// count as resource definitions.
var fileResourceTypes = map[string]bool{
	"anim": true, "animator": true, "color": true, "drawable": true,
	"font": true, "interpolator": true, "layout": true, "menu": true,
	"mipmap": true, "navigation": true, "raw": true, "transition": true,
	"xml": true,
}

// valuesTagTypes maps a values-XML child tag to its resource type.
// <macro> is an API 31 values tag; without it a macro definition was
// never collected, so a repacked AAR's macro resource kept its old
// name while every reference to it was renamed.
var valuesTagTypes = map[string]string{
	"array": "array", "bool": "bool", "color": "color",
	"dimen": "dimen", "drawable": "drawable", "fraction": "fraction",
	"id": "id", "integer": "integer", "integer-array": "array",
	"macro": "macro", "plurals": "plurals", "string": "string",
	"string-array": "array", "style": "style",
}

var plusIDRe = regexp.MustCompile(`@\+id/([A-Za-z0-9_.]+)`)

// collectResDefs walks an extracted AAR directory and collects its
// resource definitions from res/ file names, values XML, and @+id/
// references in non-values resource XML.
func collectResDefs(aarDir string) (*resourceDefs, error) {
	defs := &resourceDefs{
		defined:    make(map[resDef]bool),
		styleables: make(map[string][]string),
	}
	resDir := filepath.Join(aarDir, "res")
	err := filepath.WalkDir(resDir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			// A missing res/ dir just means the AAR defines no
			// resources — that is normal, not an error. Any other
			// walk error (e.g. an unreadable subdirectory) must
			// fail: swallowing it would build an incomplete rename
			// table and rename only part of the AAR.
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(resDir, path)
		if err != nil {
			return nil
		}
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) < 2 {
			return nil
		}
		dirType := strings.SplitN(parts[0], "-", 2)[0]
		if strings.HasPrefix(parts[0], "values") {
			// Values XML: definitions come from the document.
			if strings.HasSuffix(path, ".xml") {
				if err := defs.collectValuesXML(path); err != nil {
					return err
				}
			}
			return nil
		}
		if fileResourceTypes[dirType] {
			name := strings.TrimSuffix(parts[len(parts)-1], filepath.Ext(parts[len(parts)-1]))
			// Nine-patch drawables are abc_foo.9.png on disk but
			// abc_foo in R.txt — strip the .9 or the definition
			// never matches its R.txt row.
			name = strings.TrimSuffix(name, ".9")
			defs.defined[resDef{typ: dirType, name: name}] = true
		}
		// @+id/ definitions in non-values resource XML.
		if strings.HasSuffix(path, ".xml") {
			if data, err := os.ReadFile(path); err == nil {
				for _, m := range plusIDRe.FindAllSubmatch(data, -1) {
					defs.defined[resDef{typ: "id", name: string(m[1])}] = true
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return defs, nil
}

// collectValuesXML adds the definitions of one res/values*/...xml
// file: every child of <resources> contributes (type, name), with
// declare-styleable also recording its attrs.
//
// An <attr> directly under <resources> is always a definition. An
// <attr> inside a <declare-styleable> is a definition only when it
// declares a format or has children — otherwise it is a reference to
// an attr defined elsewhere (often android:), and renaming it would
// break that reference. The styleable's attr list keeps every child
// attr either way (as "android:name" or "name"), because the R class
// has a composite field for each of them.
//
// A malformed values file is an error, not a silent skip: stopping
// the token stream early (or on any decoder error) would leave the
// rename table incomplete and rename only part of the AAR.
func (defs *resourceDefs) collectValuesXML(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	var inResources, inStyleable bool
	var styleableName string
	type attrState struct {
		name      string
		isAndroid bool
		hasFormat bool
		children  int
	}
	var curAttr *attrState
	for {
		tok, err := dec.Token()
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return fmt.Errorf("failed to parse %s: %w", path, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "resources" && !inResources {
				inResources = true
				continue
			}
			if !inResources {
				continue
			}
			if curAttr != nil {
				curAttr.children++
			}
			name := attrValue(t.Attr, "name")
			switch t.Name.Local {
			case "attr":
				// In values XML the android: marker is part of the
				// name value: <attr name="android:textColor"/>.
				isAndroid := strings.HasPrefix(name, "android:")
				plainName := strings.TrimPrefix(name, "android:")
				if inStyleable {
					// Record in the styleable's attr list either way.
					listName := plainName
					if isAndroid {
						listName = "android:" + plainName
					}
					defs.styleables[styleableName] = append(defs.styleables[styleableName], listName)
					curAttr = &attrState{name: plainName, isAndroid: isAndroid, hasFormat: attrValue(t.Attr, "format") != ""}
				} else if name != "" {
					defs.defined[resDef{typ: "attr", name: name}] = true
				}
			case "declare-styleable":
				inStyleable = true
				styleableName = name
				if name != "" {
					defs.defined[resDef{typ: "styleable", name: name}] = true
					if _, ok := defs.styleables[name]; !ok {
						defs.styleables[name] = nil
					}
				}
			case "item":
				if typ := attrValue(t.Attr, "type"); typ != "" && name != "" {
					defs.defined[resDef{typ: typ, name: name}] = true
				}
			default:
				if typ, ok := valuesTagTypes[t.Name.Local]; ok && name != "" {
					defs.defined[resDef{typ: typ, name: name}] = true
				}
			}
		case xml.EndElement:
			if t.Name.Local == "attr" && curAttr != nil {
				// A styleable attr with a format or children is a
				// definition in its own right.
				if !curAttr.isAndroid && (curAttr.hasFormat || curAttr.children > 0) {
					defs.defined[resDef{typ: "attr", name: curAttr.name}] = true
				}
				curAttr = nil
			}
			if t.Name.Local == "declare-styleable" {
				inStyleable = false
				styleableName = ""
			}
			if t.Name.Local == "resources" {
				inResources = false
			}
		}
	}
}

// androidNS is the namespace URI of android: attributes.
const androidNS = "http://schemas.android.com/apk/res/android"

// resAutoNS is the namespace URI of res-auto (library) attributes.
const resAutoNS = "http://schemas.android.com/apk/res-auto"

// attrSpace returns the namespace URI of the attribute with the given
// local name, or "".
func attrSpace(attrs []xml.Attr, local string) string {
	for _, a := range attrs {
		if a.Name.Local == local {
			return a.Name.Space
		}
	}
	return ""
}

// attrValue returns the value of the (namespace-less) attribute with
// the given local name, or "".
func attrValue(attrs []xml.Attr, local string) string {
	for _, a := range attrs {
		if a.Name.Local == local && a.Name.Space == "" {
			return a.Value
		}
	}
	return ""
}

// subtract removes every definition of other from defs.
func (defs *resourceDefs) subtract(other *resourceDefs) {
	for d := range other.defined {
		delete(defs.defined, d)
	}
	for s := range other.styleables {
		delete(defs.styleables, s)
	}
}
