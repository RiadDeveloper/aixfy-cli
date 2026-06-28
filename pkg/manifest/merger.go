package manifest

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	AndroidNS = "http://schemas.android.com/apk/res/android"
	ToolsNS   = "http://schemas.android.com/tools"
)

var namespaceMap = map[string]string{
	AndroidNS: "android",
	ToolsNS:   "tools",
}

// Node represents an XML element node in the manifest tree.
type Node struct {
	Name     xml.Name
	Attrs    []xml.Attr
	Children []*Node
	Content  string
}

// GetAttr retrieves the value of the attribute with the given local name.
// If space is "*" it ignores the namespace check.
func (n *Node) GetAttr(space, local string) string {
	for _, attr := range n.Attrs {
		if attr.Name.Local == local && (space == "*" || attr.Name.Space == space || attr.Name.Space == "") {
			return attr.Value
		}
	}
	return ""
}

// GetAndroidName retrieves the value of the 'android:name' attribute.
func (n *Node) GetAndroidName() string {
	for _, attr := range n.Attrs {
		if attr.Name.Local == "name" && (attr.Name.Space == AndroidNS || attr.Name.Space == "android" || attr.Name.Space == "") {
			return attr.Value
		}
	}
	return ""
}

// ParseXML parses XML bytes into a Node tree.
func ParseXML(data []byte) (*Node, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	var stack []*Node
	var root *Node

	for {
		token, err := decoder.Token()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
		}

		switch t := token.(type) {
		case xml.StartElement:
			node := &Node{
				Name:  t.Name,
				Attrs: make([]xml.Attr, len(t.Attr)),
			}
			copy(node.Attrs, t.Attr)

			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				parent.Children = append(parent.Children, node)
			} else if root == nil {
				root = node
			}
			stack = append(stack, node)

		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}

		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].Content += string(t)
			}
		}
	}
	return root, nil
}

// Serialize converts a Node tree back into a formatted XML string.
func Serialize(node *Node, indent int) string {
	var buf bytes.Buffer
	serializeNode(&buf, node, levelIndent(indent), 0)
	return buf.String()
}

func levelIndent(spaces int) string {
	return strings.Repeat(" ", spaces)
}

func serializeNode(w *bytes.Buffer, node *Node, indentStr string, level int) {
	currentIndent := strings.Repeat(indentStr, level)

	w.WriteString(currentIndent)
	w.WriteString("<")
	w.WriteString(formatName(node.Name))

	for _, attr := range node.Attrs {
		w.WriteString(" ")
		w.WriteString(formatName(attr.Name))
		w.WriteString("=\"")
		w.WriteString(escapeAttrValue(attr.Value))
		w.WriteString("\"")
	}

	hasChildren := len(node.Children) > 0
	hasContent := strings.TrimSpace(node.Content) != ""

	if !hasChildren && !hasContent {
		w.WriteString(" />\n")
		return
	}

	w.WriteString(">")

	if hasChildren {
		w.WriteString("\n")
		for _, child := range node.Children {
			serializeNode(w, child, indentStr, level+1)
		}
		w.WriteString(currentIndent)
	} else if hasContent {
		w.WriteString(escapeContent(node.Content))
	}

	w.WriteString("</")
	w.WriteString(formatName(node.Name))
	w.WriteString(">\n")
}

func formatName(name xml.Name) string {
	if name.Space == "xmlns" {
		return "xmlns:" + name.Local
	}
	if prefix, ok := namespaceMap[name.Space]; ok {
		return prefix + ":" + name.Local
	}
	if name.Space != "" && !strings.Contains(name.Space, "/") {
		return name.Space + ":" + name.Local
	}
	return name.Local
}

func escapeAttrValue(s string) string {
	var buf bytes.Buffer
	xml.EscapeText(&buf, []byte(s))
	res := buf.String()
	res = strings.ReplaceAll(res, "\"", "&quot;")
	return res
}

func escapeContent(s string) string {
	var buf bytes.Buffer
	xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

func findOrCreateChild(parent *Node, space, local string) *Node {
	for _, child := range parent.Children {
		if child.Name.Local == local && (space == "*" || child.Name.Space == space || child.Name.Space == "") {
			return child
		}
	}
	newChild := &Node{
		Name: xml.Name{Space: space, Local: local},
	}
	parent.Children = append(parent.Children, newChild)
	return newChild
}

func findDuplicateNode(nodes []*Node, elementLocal string, nameAttr string) *Node {
	for _, node := range nodes {
		if node.Name.Local == elementLocal {
			if node.GetAndroidName() == nameAttr {
				return node
			}
		}
	}
	return nil
}

func nodesEqual(n1, n2 *Node) bool {
	if n1.Name.Local != n2.Name.Local || n1.Name.Space != n2.Name.Space {
		return false
	}
	if len(n1.Attrs) != len(n2.Attrs) {
		return false
	}
	for _, a1 := range n1.Attrs {
		found := false
		for _, a2 := range n2.Attrs {
			if a1.Name.Local == a2.Name.Local && a1.Name.Space == a2.Name.Space && a1.Value == a2.Value {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if len(n1.Children) != len(n2.Children) {
		return false
	}
	for i := range n1.Children {
		if !nodesEqual(n1.Children[i], n2.Children[i]) {
			return false
		}
	}
	return strings.TrimSpace(n1.Content) == strings.TrimSpace(n2.Content)
}

func cloneNode(n *Node) *Node {
	clone := &Node{
		Name:    n.Name,
		Content: n.Content,
		Attrs:   make([]xml.Attr, len(n.Attrs)),
	}
	copy(clone.Attrs, n.Attrs)
	clone.Children = make([]*Node, len(n.Children))
	for i, child := range n.Children {
		clone.Children[i] = cloneNode(child)
	}
	return clone
}

func mergeChildren(dest, src *Node) {
	for _, srcChild := range src.Children {
		srcName := srcChild.GetAndroidName()
		if srcName != "" {
			duplicate := findDuplicateNode(dest.Children, srcChild.Name.Local, srcName)
			if duplicate == nil {
				dest.Children = append(dest.Children, cloneNode(srcChild))
			}
		} else {
			found := false
			for _, destChild := range dest.Children {
				if nodesEqual(destChild, srcChild) {
					found = true
					break
				}
			}
			if !found {
				dest.Children = append(dest.Children, cloneNode(srcChild))
			}
		}
	}
}

func mergeQueriesChildren(dest, src *Node) {
	for _, srcChild := range src.Children {
		if srcChild.Name.Local == "package" {
			name := srcChild.GetAndroidName()
			if name != "" {
				duplicate := findDuplicateNode(dest.Children, "package", name)
				if duplicate == nil {
					dest.Children = append(dest.Children, cloneNode(srcChild))
				}
			}
		} else if srcChild.Name.Local == "provider" {
			auth := srcChild.GetAttr("*", "authorities")
			duplicate := findQueriesProviderByAuth(dest.Children, auth)
			if duplicate == nil {
				dest.Children = append(dest.Children, cloneNode(srcChild))
			}
		} else {
			found := false
			for _, destChild := range dest.Children {
				if nodesEqual(destChild, srcChild) {
					found = true
					break
				}
			}
			if !found {
				dest.Children = append(dest.Children, cloneNode(srcChild))
			}
		}
	}
}

func findQueriesProviderByAuth(nodes []*Node, auth string) *Node {
	for _, node := range nodes {
		if node.Name.Local == "provider" && node.GetAttr("*", "authorities") == auth {
			return node
		}
	}
	return nil
}

// Merge reads the main AndroidManifest.xml and a slice of library manifest paths,
// merges them together, replaces standard placeholders and themes, and writes
// the output manifest file.
func Merge(mainPath string, libPaths []string, outputPath string) error {
	mainData, err := os.ReadFile(mainPath)
	if err != nil {
		return fmt.Errorf("failed to read main manifest: %v", err)
	}

	mainRoot, err := ParseXML(mainData)
	if err != nil {
		return fmt.Errorf("failed to parse main manifest: %v", err)
	}

	if mainRoot.Name.Local != "manifest" {
		return fmt.Errorf("invalid manifest root element: %s", mainRoot.Name.Local)
	}

	mainApp := findOrCreateChild(mainRoot, AndroidNS, "application")
	mainApp.Name.Space = AndroidNS

	for _, libPath := range libPaths {
		libData, err := os.ReadFile(libPath)
		if err != nil {
			return fmt.Errorf("failed to read library manifest %s: %v", libPath, err)
		}

		libRoot, err := ParseXML(libData)
		if err != nil {
			return fmt.Errorf("failed to parse library manifest %s: %v", libPath, err)
		}

		if libRoot.Name.Local != "manifest" {
			continue
		}

		libPackage := libRoot.GetAttr("", "package")
		if libPackage == "" {
			libPackage = libRoot.GetAttr("*", "package")
		}
		if libPackage != "" {
			resolveRelativeClassNames(libRoot, libPackage)
		}

		for _, libChild := range libRoot.Children {
			switch libChild.Name.Local {
			case "uses-permission", "uses-permission-sdk-23", "uses-feature":
				name := libChild.GetAndroidName()
				if name != "" {
					duplicate := findDuplicateNode(mainRoot.Children, libChild.Name.Local, name)
					if duplicate == nil {
						mainRoot.Children = append(mainRoot.Children, cloneNode(libChild))
					}
				} else {
					found := false
					for _, mainChild := range mainRoot.Children {
						if nodesEqual(mainChild, libChild) {
							found = true
							break
						}
					}
					if !found {
						mainRoot.Children = append(mainRoot.Children, cloneNode(libChild))
					}
				}

			case "queries":
				mainQueries := findOrCreateChild(mainRoot, "", "queries")
				mergeQueriesChildren(mainQueries, libChild)

			case "application":
				mergeChildren(mainApp, libChild)
			}
		}
	}

	// Process the node tree to strip tools, replace placeholders and themes
	processNodeTree(mainRoot)

	// Serialize merged manifest to string
	mergedXML := "<?xml version=\"1.0\" encoding=\"utf-8\"?>\n" + Serialize(mainRoot, 4)

	// Ensure parent directory exists
	parentDir := strings.ReplaceAll(outputPath, "\\", "/")
	if lastIdx := strings.LastIndex(parentDir, "/"); lastIdx != -1 {
		pDir := parentDir[:lastIdx]
		if err := os.MkdirAll(pDir, 0755); err != nil {
			return fmt.Errorf("failed to create output parent directory: %v", err)
		}
	}

	err = os.WriteFile(outputPath, []byte(mergedXML), 0644)
	if err != nil {
		return fmt.Errorf("failed to write merged manifest: %v", err)
	}

	return nil
}

func processNodeTree(node *Node) {
	// Filter children to remove elements in tools namespace
	var cleanChildren []*Node
	for _, child := range node.Children {
		if child.Name.Space == ToolsNS || child.Name.Space == "tools" {
			continue
		}
		processNodeTree(child)
		cleanChildren = append(cleanChildren, child)
	}
	node.Children = cleanChildren

	// Filter attributes to remove tools namespace and perform replacements
	var cleanAttrs []xml.Attr
	for _, attr := range node.Attrs {
		if attr.Name.Space == ToolsNS || attr.Name.Space == "tools" || (attr.Name.Space == "xmlns" && attr.Name.Local == "tools") {
			continue
		}
		if attr.Name.Local == "theme" && (attr.Name.Space == AndroidNS || attr.Name.Space == "android" || attr.Name.Space == "") {
			if strings.HasPrefix(attr.Value, "@style/") {
				attr.Value = "@android:style/Theme.Translucent.NoTitleBar"
			}
		}
		attr.Value = strings.ReplaceAll(attr.Value, "${applicationId}", "%packageName%")
		cleanAttrs = append(cleanAttrs, attr)
	}
	node.Attrs = cleanAttrs

	node.Content = strings.ReplaceAll(node.Content, "${applicationId}", "%packageName%")
}

func resolveClassName(value string, packageName string) string {
	if value == "" || packageName == "" {
		return value
	}
	if strings.HasPrefix(value, ".") {
		return packageName + value
	}
	if !strings.Contains(value, ".") {
		return packageName + "." + value
	}
	return value
}

func resolveRelativeClassNames(node *Node, packageName string) {
	for i, attr := range node.Attrs {
		isClassName := false
		if attr.Name.Local == "name" && (attr.Name.Space == AndroidNS || attr.Name.Space == "android" || attr.Name.Space == "") {
			switch node.Name.Local {
			case "application", "activity", "service", "receiver", "provider", "instrumentation", "activity-alias":
				isClassName = true
			}
		} else if attr.Name.Local == "targetActivity" && (attr.Name.Space == AndroidNS || attr.Name.Space == "android" || attr.Name.Space == "") {
			isClassName = true
		} else if attr.Name.Local == "backupAgent" && (attr.Name.Space == AndroidNS || attr.Name.Space == "android" || attr.Name.Space == "") {
			isClassName = true
		}

		if isClassName {
			node.Attrs[i].Value = resolveClassName(attr.Value, packageName)
		}
	}

	for _, child := range node.Children {
		resolveRelativeClassNames(child, packageName)
	}
}
