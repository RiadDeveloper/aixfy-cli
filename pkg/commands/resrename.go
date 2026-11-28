package commands

import (
	"bytes"
	"encoding/xml"
	"io"
	"path/filepath"
	"regexp"
	"strings"
)

// Renaming resources inside a repackaged AAR (round 6, AAR renaming).
//
// Every defined resource name becomes <prefix><name>, where the
// prefix is <extension-package with dots as underscores>_repacked_.
// Anything not in the defined set is left alone. Resource ids (@+id/)
// are exempt — they are never renamed.
//
// The rewriting is a token-stream pass over the XML with Go's
// encoding/xml (see the design doc §2.5): references in attribute
// values and text nodes, res-auto attribute names, values-file name
// attributes, style parents and items, styleable attrs, the manifest
// (package + class names), and custom-view tag names in layouts.
//
// One encoding/xml quirk matters: the decoder returns xmlns
// declarations as ordinary attributes, and the encoder would re-emit
// them with a mangled `_xmlns:` prefix. The encoder re-declares
// exactly the prefixes the attributes actually use, so the
// declarations are dropped from the token stream here and the
// `android:` / `app:` / `ns1:` prefixes come back clean.

var (
	// @type/name or @+type/name — full-value match.
	resourceRefRe = regexp.MustCompile(`^@(\+?)([a-z]+)/([\w.]+)$`)
	// ?attr/name or ?name — full-value match.
	themeRefRe = regexp.MustCompile(`^\?(attr/)?([A-Za-z_]\w*)$`)
)

// resourceField maps a resource name to its R-field form: Java field
// names cannot contain '.' or ':', so both become '_'.
func resourceField(name string) string {
	return strings.NewReplacer(".", "_", ":", "_").Replace(name)
}

// renameReference rewrites one attribute value (or trimmed text node)
// that is a resource reference, using the rename table. Values that
// are not references, or whose (type, name) is not in the table, are
// returned unchanged.
func renameReference(value string, rename func(typ, name string) (string, bool)) string {
	if m := resourceRefRe.FindStringSubmatch(value); m != nil {
		if newName, ok := rename(m[2], m[3]); ok {
			return "@" + m[1] + m[2] + "/" + newName
		}
		return value
	}
	if m := themeRefRe.FindStringSubmatch(value); m != nil {
		if newName, ok := rename("attr", m[2]); ok {
			return "?" + m[1] + newName
		}
		return value
	}
	return value
}

// renameResFilePath renames a res/<dir>/<name>.<ext> path when
// (dir-type, name) is defined. Only the 13 file types count.
func renameResFilePath(relPath string, rename func(typ, name string) (string, bool)) string {
	parts := strings.Split(relPath, "/")
	if len(parts) < 3 || parts[0] != "res" {
		return relPath
	}
	dirType := strings.SplitN(parts[1], "-", 2)[0]
	if !fileResourceTypes[dirType] {
		return relPath
	}
	base := parts[len(parts)-1]
	ext := filepath.Ext(base)
	name := strings.TrimSuffix(base, ext)
	// Nine-patch files are abc_foo.9.png on disk but abc_foo in
	// R.txt — look the canonical name up, then keep the .9.
	ninePatch := strings.HasSuffix(name, ".9")
	if ninePatch {
		name = strings.TrimSuffix(name, ".9")
	}
	if newName, ok := rename(dirType, name); ok {
		if ninePatch {
			newName += ".9"
		}
		parts[len(parts)-1] = newName + ext
		return strings.Join(parts, "/")
	}
	return relPath
}

// rewriteXML runs a token-stream rewrite over an XML document: the
// visitor may replace tokens, and the result is re-encoded. xmlns
// declarations are dropped (the encoder re-declares the prefixes it
// uses), and a ProcInst / comment / CharData passes through untouched.
func rewriteXML(data []byte, visit func(tok xml.Token) xml.Token) ([]byte, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var buf bytes.Buffer
	enc := xml.NewEncoder(&buf)
	for {
		tok, err := dec.Token()
		if err != nil {
			// Only EOF ends the stream: any other decoder error
			// (malformed XML) must fail the rewrite, not return the
			// partial output as success.
			if err == io.EOF {
				break
			}
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok {
			kept := se.Attr[:0]
			for _, a := range se.Attr {
				if a.Name.Space == "xmlns" || a.Name.Local == "xmlns" {
					continue
				}
				kept = append(kept, a)
			}
			se.Attr = kept
			tok = se
		}
		if visit != nil {
			tok = visit(tok)
		}
		if tok == nil {
			continue
		}
		if err := enc.EncodeToken(tok); err != nil {
			return nil, err
		}
	}
	if err := enc.Flush(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// rewriteResourceXML rewrites one resource XML file of a repackaged
// AAR. valuesFile selects the values-file rules (name attributes,
// style parents and items, styleable attrs, the short-id fix).
func rewriteResourceXML(data []byte, rename func(typ, name string) (string, bool), valuesFile bool, classRename func(string) (string, bool)) ([]byte, error) {
	// Element stack, for <style> / <declare-styleable> context.
	var stack []string
	inID := false // inside a <id> element being rewritten to <item>
	return rewriteXML(data, func(tok xml.Token) xml.Token {
		switch t := tok.(type) {
		case xml.StartElement:
			local := t.Name.Local
			// Custom-view tag names in layouts name relocated classes.
			if classRename != nil && t.Name.Space == "" && strings.Contains(local, ".") {
				if renamed, ok := classRename(local); ok {
					t.Name.Local = renamed
					local = renamed
				}
			}
			// The short-id fix (values files only): <id .../> becomes
			// <item type="id" .../>, the long form App Inventor's
			// aapt accepts.
			if valuesFile && local == "id" {
				t.Name.Local = "item"
				hasType := false
				for _, a := range t.Attr {
					if a.Name.Local == "type" {
						hasType = true
					}
				}
				if !hasType {
					t.Attr = append(t.Attr, xml.Attr{Name: xml.Name{Local: "type"}, Value: "id"})
				}
				inID = true
				local = "item"
			}
			// Rewrite every attribute.
			for i, a := range t.Attr {
				if a.Name.Space == resAutoNS {
					// res-auto attributes are library attributes
					// resolved by name: rename the local name too.
					if newName, ok := rename("attr", a.Name.Local); ok {
						t.Attr[i].Name.Local = newName
					}
					// The value is a plain reference too: without
					// this rewrite a value like
					// app:customAttr="@drawable/icon" keeps the
					// old resource name while the file itself is
					// renamed, leaving a dangling reference in
					// the repacked AAR.
					t.Attr[i].Value = rewritePlainAttrValue(a.Value, rename, classRename)
					continue
				}
				if valuesFile && a.Name.Local == "name" && a.Name.Space == "" {
					t.Attr[i].Value = rewriteNameAttr(local, t.Attr, stack, rename)
					continue
				}
				if valuesFile && a.Name.Local == "parent" && local == "style" {
					// A @style/... parent is renamed as a reference;
					// a bare dotted name gets an implied
					// @style/<renamed parent>.
					if strings.HasPrefix(a.Value, "@") || strings.HasPrefix(a.Value, "?") {
						t.Attr[i].Value = renameReference(a.Value, rename)
					} else if newName, ok := rename("style", a.Value); ok {
						t.Attr[i].Value = "@style/" + newName
					}
					continue
				}
				t.Attr[i].Value = rewritePlainAttrValue(a.Value, rename, classRename)
			}
			stack = append(stack, local)
			return t
		case xml.EndElement:
			// End tags of renamed custom-view elements must match
			// their start tags, or the XML is malformed.
			if classRename != nil && t.Name.Space == "" && strings.Contains(t.Name.Local, ".") {
				if renamed, ok := classRename(t.Name.Local); ok {
					t.Name.Local = renamed
				}
			}
			if inID && t.Name.Local == "id" {
				inID = false
				t.Name.Local = "item"
			}
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			return t
		case xml.CharData:
			// Text nodes: rename the first reference in the trimmed
			// value, keeping the surrounding whitespace.
			s := string(t)
			trimmed := strings.TrimSpace(s)
			if renamed := renameReference(trimmed, rename); renamed != trimmed {
				lead := s[:len(s)-len(strings.TrimLeft(s, " \t\r\n"))]
				trail := s[len(strings.TrimRight(s, " \t\r\n")):]
				return xml.CharData(lead + renamed + trail)
			}
			return t
		}
		return tok
	})
}

// fixShortIds rewrites bare <id .../> elements in a values XML file
// to the long form <item type="id" .../>. App Inventor's aapt (v1)
// rejects the bare form — "Found tag id where item is expected" —
// and the build server's ResourceMerger copies the node verbatim
// into the merged resources, so a shipped AAR carrying one breaks
// the app build. This is the same conversion rewriteResourceXML
// applies for repackaged AARs, extracted as a values-only, id-only
// pass so staging can apply it to every shipped AAR. Callers should
// only invoke it when the file actually contains a bare <id> (a
// cheap bytes.Contains pre-check), so every other values file keeps
// its exact bytes.
func fixShortIds(data []byte) ([]byte, error) {
	inID := false // inside an <id> element being rewritten to <item>
	return rewriteXML(data, func(tok xml.Token) xml.Token {
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "id" {
				t.Name.Local = "item"
				hasType := false
				for _, a := range t.Attr {
					if a.Name.Local == "type" {
						hasType = true
					}
				}
				if !hasType {
					t.Attr = append(t.Attr, xml.Attr{Name: xml.Name{Local: "type"}, Value: "id"})
				}
				inID = true
			}
			return t
		case xml.EndElement:
			if inID && t.Name.Local == "id" {
				inID = false
				t.Name.Local = "item"
			}
			return t
		default:
			return tok
		}
	})
}

// rewriteNameAttr renames the `name` attribute of a values-file
// element by the element's resource type. `attrs` is the element's
// full attribute list (needed for <item type="...">); `stack` is the
// element stack, whose top is the parent element.
func rewriteNameAttr(elemLocal string, attrs []xml.Attr, stack []string, rename func(typ, name string) (string, bool)) string {
	name := attrValue(attrs, "name")
	if name == "" {
		return name
	}
	parent := ""
	if len(stack) > 0 {
		parent = stack[len(stack)-1]
	}
	switch elemLocal {
	case "attr":
		// Inside a declare-styleable, <attr name="android:x"/> is
		// a framework reference — never rename it.
		if strings.HasPrefix(name, "android:") {
			return name
		}
		if newName, ok := rename("attr", name); ok {
			return newName
		}
		return name
	case "declare-styleable":
		if newName, ok := rename("styleable", name); ok {
			return newName
		}
		return name
	case "item":
		if parent == "style" {
			// <item> inside <style> names an attr.
			if newName, ok := rename("attr", name); ok {
				return newName
			}
			return name
		}
		if typ := attrValue(attrs, "type"); typ != "" {
			if newName, ok := rename(typ, name); ok {
				return newName
			}
		}
		return name
	default:
		if typ, ok := valuesTagTypes[elemLocal]; ok {
			if newName, ok := rename(typ, name); ok {
				return newName
			}
		}
		return name
	}
}

// rewritePlainAttrValue rewrites a non-name attribute value: a
// resource reference (@type/name, ?attr/name) or a class name.
func rewritePlainAttrValue(value string, rename func(typ, name string) (string, bool), classRename func(string) (string, bool)) string {
	if strings.HasPrefix(value, "@") || strings.HasPrefix(value, "?") {
		return renameReference(value, rename)
	}
	if classRename != nil {
		if renamed, ok := classRename(value); ok {
			return renamed
		}
	}
	return value
}

// rewriteManifestXML rewrites an AAR's AndroidManifest.xml for
// repackaging: relative class names are expanded against the original
// package first, then the package is rewritten to
// <ext>.repacked.<original>, and class names are renamed. Bare class
// names ("MyReceiver") expand against the manifest's package first,
// exactly like ".MyReceiver" — both are relative names by Android's
// rule. Intent
// action/category values are kept byte-identical (they are names, not
// classes). A provider's android:authorities and a custom
// <permission>/<permission-group>/<permission-tree> (and matching
// <uses-permission>, <uses-permission-sdk-23> and
// <uses-permission-sdk-m>) android:name are re-rooted under the new
// package, or two extensions shipping the same AAR collide at install
// time (INSTALL_FAILED_CONFLICTING_PROVIDER). A component's
// android:permission / readPermission / writePermission is re-rooted
// the same way, or it guards the component with a permission name
// that no longer exists. A <meta-data> android:name
// is an opaque key string, never a class name, and is never renamed.
func rewriteManifestXML(data []byte, origPkg, newPkg string, rename func(typ, name string) (string, bool), classRename func(string) (string, bool)) ([]byte, error) {
	// Component elements whose android:name-style attributes hold
	// class names, and the attributes to expand/rename in them.
	componentElems := map[string]bool{
		"application": true, "activity": true, "activity-alias": true,
		"service": true, "receiver": true, "provider": true,
		"instrumentation": true,
	}
	componentAttrs := map[string]bool{
		"name": true, "targetActivity": true, "parentActivityName": true,
		"backupAgent": true, "manageSpaceActivity": true,
		"appComponentFactory": true,
	}
	return rewriteXML(data, func(tok xml.Token) xml.Token {
		switch t := tok.(type) {
		case xml.StartElement:
			local := t.Name.Local
			for i, a := range t.Attr {
				// The manifest's own package.
				if local == "manifest" && a.Name.Local == "package" && a.Name.Space == "" {
					t.Attr[i].Value = newPkg
					continue
				}
				// Intent names are kept, never renamed.
				if local == "action" || local == "category" {
					continue
				}
				// A provider's authorities are scoped to the AAR's
				// package: re-root each ;-separated authority under
				// the repackaged package.
				if local == "provider" && a.Name.Local == "authorities" {
					t.Attr[i].Value = repackageAuthority(a.Value, origPkg, newPkg)
					continue
				}
				// A custom permission's name (and a uses-permission
				// naming it) is scoped to the AAR's package too.
				// <uses-permission-sdk-23> and
				// <uses-permission-sdk-m> name the same permission
				// for Android 6.0+ (API 23+), so they are re-rooted
				// exactly like <uses-permission> — dropping them
				// would request the permission under the wrong name.
				// <permission-tree> names are package-scoped
				// exactly like <permission> (FP2-12): leaving one
				// behind while its <permission> entries move
				// collides two extensions shipping the same
				// repackaged AAR at install time.
				if (local == "permission" || local == "permission-group" || local == "permission-tree" || local == "uses-permission" || local == "uses-permission-sdk-23" || local == "uses-permission-sdk-m") && a.Name.Local == "name" {
					t.Attr[i].Value = repackagePackagePrefix(a.Value, origPkg, newPkg)
					continue
				}
				// FP2-13: a component's android:permission /
				// readPermission / writePermission names a
				// permission scoped to the AAR's package —
				// usually one the same AAR declares (and
				// re-roots above). Re-root it the same way, or
				// the component guards itself with a permission
				// name that no longer exists and becomes
				// uncallable. Framework permissions
				// (android.permission.*) are untouched:
				// repackagePackagePrefix only rewrites values
				// under the AAR's own package.
				if componentElems[local] && (a.Name.Local == "permission" || a.Name.Local == "readPermission" || a.Name.Local == "writePermission") {
					t.Attr[i].Value = repackagePackagePrefix(a.Value, origPkg, newPkg)
					continue
				}
				// Resource references (android:icon="@mipmap/..." etc).
				if strings.HasPrefix(a.Value, "@") || strings.HasPrefix(a.Value, "?") {
					t.Attr[i].Value = renameReference(a.Value, rename)
					continue
				}
				// <meta-data android:name> is an opaque key string,
				// not a class: never rename it, even when it happens
				// to equal a relocated class (S-3). The value is
				// skipped too — it is a string, not a reference.
				if local == "meta-data" {
					continue
				}
				// Class names in component elements: expand a
				// relative name first, then rename. A leading "."
				// is relative to the manifest's package, and so is
				// a bare name with no dot at all ("MyReceiver" in
				// a manifest means <package>.MyReceiver by
				// Android's own rule) — both must expand before
				// the rename lookup, or the bare name matches no
				// relocated class and ships unchanged while the
				// class itself moves.
				if componentElems[local] && componentAttrs[a.Name.Local] {
					v := a.Value
					if strings.HasPrefix(v, ".") {
						v = origPkg + v
					} else if v != "" && !strings.Contains(v, ".") {
						v = origPkg + "." + v
					}
					if renamed, ok := classRename(v); ok {
						t.Attr[i].Value = renamed
					} else if v != a.Value {
						t.Attr[i].Value = v
					}
					continue
				}
				// Any other value that names a relocated class.
				if classRename != nil {
					if renamed, ok := renameClassValue(a.Value, classRename); ok {
						t.Attr[i].Value = renamed
					}
				}
			}
			return t
		case xml.EndElement:
			return t
		case xml.CharData:
			s := string(t)
			trimmed := strings.TrimSpace(s)
			if renamed := renameReference(trimmed, rename); renamed != trimmed {
				lead := s[:len(s)-len(strings.TrimLeft(s, " \t\r\n"))]
				trail := s[len(strings.TrimRight(s, " \t\r\n")):]
				return xml.CharData(lead + renamed + trail)
			}
			return t
		}
		return tok
	})
}

// repackagePackagePrefix replaces a leading origPkg (or origPkg + ".")
// with newPkg; anything else is returned unchanged.
func repackagePackagePrefix(value, origPkg, newPkg string) string {
	if value == origPkg {
		return newPkg
	}
	if strings.HasPrefix(value, origPkg+".") {
		return newPkg + value[len(origPkg):]
	}
	return value
}

// repackageAuthority re-roots every ;-separated authority under the
// repackaged package.
func repackageAuthority(value, origPkg, newPkg string) string {
	parts := strings.Split(value, ";")
	for i, p := range parts {
		parts[i] = repackagePackagePrefix(strings.TrimSpace(p), origPkg, newPkg)
	}
	return strings.Join(parts, ";")
}

// renameClassValue renames a value that names a relocated class. A
// value containing ':' is split at the last colon and only the part
// after it is renamed, so prefixed values survive.
func renameClassValue(value string, classRename func(string) (string, bool)) (string, bool) {
	if i := strings.LastIndex(value, ":"); i >= 0 {
		if renamed, ok := classRename(value[i+1:]); ok {
			return value[:i+1] + renamed, true
		}
		return "", false
	}
	return classRename(value)
}
