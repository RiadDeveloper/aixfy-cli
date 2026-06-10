package resolver

import (
	"math/big"
	"strings"
)

// Qualifier orders
const (
	AlphaOrder     = 0
	BetaOrder      = 1
	MilestoneOrder = 2
	RcOrder        = 3
	SnapshotOrder  = 4
	ReleaseOrder   = 5
	SpOrder        = 6
	UnknownOrder   = 7
)

// Qualifier represents a Maven version qualifier.
type Qualifier struct {
	Value string
	Order int
}

func NewQualifier(s string) Qualifier {
	normalized := strings.ToLower(s)
	switch normalized {
	case "alpha":
		return Qualifier{Value: "alpha", Order: AlphaOrder}
	case "beta":
		return Qualifier{Value: "beta", Order: BetaOrder}
	case "milestone":
		return Qualifier{Value: "milestone", Order: MilestoneOrder}
	case "rc", "cr":
		return Qualifier{Value: "rc", Order: RcOrder}
	case "snapshot":
		return Qualifier{Value: "snapshot", Order: SnapshotOrder}
	case "", "final", "ga", "release":
		return Qualifier{Value: "", Order: ReleaseOrder}
	case "sp":
		return Qualifier{Value: "sp", Order: SpOrder}
	default:
		return Qualifier{Value: normalized, Order: UnknownOrder}
	}
}

func (q Qualifier) IsNull() bool {
	return q.Order == ReleaseOrder
}

func (q Qualifier) CompareTo(other Qualifier) int {
	if q.Order != other.Order {
		if q.Order < other.Order {
			return -1
		}
		return 1
	}
	if q.Order == UnknownOrder {
		return strings.Compare(q.Value, other.Value)
	}
	return 0
}

// VersionItem interface for version tokens.
type VersionItem interface {
	IsNull() bool
	CompareTo(other VersionItem) int
	String() string
}

// IntItem represents a numeric version segment.
type IntItem struct {
	Value *big.Int
}

func NewIntItem(val *big.Int) IntItem {
	return IntItem{Value: val}
}

func (i IntItem) IsNull() bool {
	return i.Value.Sign() == 0
}

func (i IntItem) CompareTo(other VersionItem) int {
	switch o := other.(type) {
	case IntItem:
		return i.Value.Cmp(o.Value)
	case StringItem, ListItem:
		return 1 // Number > String, Number > List
	default:
		return 1
	}
}

func (i IntItem) String() string {
	return i.Value.String()
}

// StringItem represents a qualifier version segment.
type StringItem struct {
	Value     string
	Qual      Qualifier
}

func NewStringItem(val string, followedByDigit bool) StringItem {
	expanded := val
	if followedByDigit && len(val) == 1 {
		switch strings.ToLower(val) {
		case "a":
			expanded = "alpha"
		case "b":
			expanded = "beta"
		case "m":
			expanded = "milestone"
		}
	}
	return StringItem{
		Value: val,
		Qual:  NewQualifier(expanded),
	}
}

func (s StringItem) IsNull() bool {
	return s.Qual.IsNull()
}

func (s StringItem) CompareTo(other VersionItem) int {
	switch o := other.(type) {
	case IntItem:
		return -1 // String < Number
	case StringItem:
		return s.Qual.CompareTo(o.Qual)
	case ListItem:
		if len(o.Items) == 0 {
			return 1 // String > empty List
		}
		return -1 // String < List
	default:
		return -1
	}
}

func (s StringItem) String() string {
	return s.Value
}

// ListItem represents a nested list of version items.
type ListItem struct {
	Items []VersionItem
}

func (l ListItem) IsNull() bool {
	return len(l.Items) == 0
}

func (l ListItem) CompareTo(other VersionItem) int {
	switch o := other.(type) {
	case IntItem:
		return -1 // List < Number
	case StringItem:
		if len(l.Items) == 0 {
			if o.Qual.IsNull() {
				return 0
			}
			return -1
		}
		return 1
	case ListItem:
		return l.compareLists(o.Items)
	default:
		return -1
	}
}

func (l ListItem) compareLists(otherItems []VersionItem) int {
	i, j := 0, 0
	for {
		hasThis := i < len(l.Items)
		hasOther := j < len(otherItems)

		if !hasThis && !hasOther {
			return 0
		}

		var thisItem VersionItem
		var otherItem VersionItem

		if hasThis {
			thisItem = l.Items[i]
		}
		if hasOther {
			otherItem = otherItems[j]
		}

		if !hasThis {
			thisItem = nullFor(otherItem)
		}
		if !hasOther {
			otherItem = nullFor(thisItem)
		}

		res := thisItem.CompareTo(otherItem)
		if res != 0 {
			return res
		}

		i++
		j++
	}
}

func nullFor(item VersionItem) VersionItem {
	switch item.(type) {
	case IntItem:
		return IntItem{Value: big.NewInt(0)}
	case StringItem:
		return StringItem{Value: "", Qual: NewQualifier("")}
	default:
		return ListItem{Items: []VersionItem{}}
	}
}

func (l ListItem) String() string {
	var sb strings.Builder
	for idx, item := range l.Items {
		if idx > 0 {
			if _, isList := item.(ListItem); isList {
				sb.WriteString("-")
			} else {
				sb.WriteString(".")
			}
		}
		sb.WriteString(item.String())
	}
	return sb.String()
}

// MavenVersion is parsed version that can be ordered.
type MavenVersion struct {
	Original  string
	Items     ListItem
	Canonical string
}

func ParseMavenVersion(version string) MavenVersion {
	parsedItems := parseVersionString(version)
	canonical := computeCanonical(parsedItems.Items)
	return MavenVersion{
		Original:  version,
		Items:     parsedItems,
		Canonical: canonical,
	}
}

func isDigitChar(c byte) bool {
	return c >= '0' && c <= '9'
}

func parseVersionString(version string) ListItem {
	return parseVersionStringRecursive(strings.ToLower(version))
}

func parseVersionStringRecursive(version string) ListItem {
	// Let's do simple tokenization.
	// Split by "." and "-"
	// A token transition from digit to alpha also counts as a separator.
	// Let's write a scanner.
	var items []VersionItem
	
	// A helper to parse nested structures.
	// In Maven, a hyphen '-' splits the version into list groups.
	// For example, "1.0-alpha-1" -> [1, 0, [alpha, [1]]]
	// Let's implement a simple parser:
	// We scan the string and generate tokens.
	tokens := tokenize(version)
	
	// Parse tokens into items
	items = parseTokens(tokens)
	normalizeList(&items)
	return ListItem{Items: items}
}

type token struct {
	text    string
	isDigit bool
	isSep   bool
	sepChar byte
}

func tokenize(s string) []token {
	var tokens []token
	i := 0
	for i < len(s) {
		c := s[i]
		if c == '.' || c == '-' || c == '_' {
			tokens = append(tokens, token{text: string(c), isSep: true, sepChar: c})
			i++
			continue
		}
		
		isDigit := isDigitChar(c)
		start := i
		for i < len(s) {
			nextC := s[i]
			if nextC == '.' || nextC == '-' || nextC == '_' {
				break
			}
			if isDigitChar(nextC) != isDigit {
				break
			}
			i++
		}
		tokens = append(tokens, token{text: s[start:i], isDigit: isDigit})
	}
	return tokens
}

func parseTokens(tokens []token) []VersionItem {
	return parseTokensWithStack(tokens)
}

func parseTokensWithStack(tokens []token) []VersionItem {
	// A clean way to build nested slices:
	// Every time we see a hyphen, we create a sublist and push it onto a stack.
	// But in Go, slices copy headers, so modifying nested slice headers is tricky.
	// We can define a Node structure instead, then convert Node tree to VersionItem tree!
	type node struct {
		isList bool
		item   VersionItem
		list   []*node
	}
	
	root := &node{isList: true, list: []*node{}}
	current := root
	stack := []*node{root}
	
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		if t.isSep {
			if t.sepChar == '-' || t.sepChar == '_' {
				// Create sublist node
				sub := &node{isList: true, list: []*node{}}
				current.list = append(current.list, sub)
				current = sub
				stack = append(stack, sub)
			}
			continue
		}
		
		// Determine if followed by a digit
		followedByDigit := false
		if !t.isDigit && i+1 < len(tokens) {
			// If next token is not separator and is digit, or next-next token is digit after a transition
			if !tokens[i+1].isSep && tokens[i+1].isDigit {
				followedByDigit = true
			}
		}
		
		item := parseItem(t.isDigit, t.text, followedByDigit)
		current.list = append(current.list, &node{item: item})
	}
	
	// Build the final VersionItem list from the node tree
	var build func(*node) VersionItem
	build = func(n *node) VersionItem {
		if !n.isList {
			return n.item
		}
		items := make([]VersionItem, 0, len(n.list))
		for _, child := range n.list {
			items = append(items, build(child))
		}
		// Normalize lists
		normalizeList(&items)
		return ListItem{Items: items}
	}
	
	// Convert stack of nodes
	result := make([]VersionItem, 0, len(root.list))
	for _, n := range root.list {
		result = append(result, build(n))
	}
	normalizeList(&result)
	return result
}

func parseItem(isDigit bool, text string, followedByDigit bool) VersionItem {
	if isDigit {
		stripped := stripLeadingZeroes(text)
		val := new(big.Int)
		val.SetString(stripped, 10)
		return IntItem{Value: val}
	}
	return NewStringItem(text, followedByDigit)
}

func stripLeadingZeroes(s string) string {
	if len(s) == 0 {
		return "0"
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return s[i:]
		}
	}
	return "0"
}

func normalizeList(list *[]VersionItem) {
	for i := len(*list) - 1; i >= 0; i-- {
		item := (*list)[i]
		if item.IsNull() {
			*list = append((*list)[:i], (*list)[i+1:]...)
		} else {
			if _, isList := item.(ListItem); isList {
				// Recursively normalized, but if it is not a list, we stop
				break
			}
			break
		}
	}
}

func computeCanonical(items []VersionItem) string {
	var parts []string
	for idx, item := range items {
		if idx > 0 {
			if _, isList := item.(ListItem); isList {
				parts = append(parts, "-")
			} else {
				parts = append(parts, ".")
			}
		}
		switch val := item.(type) {
		case IntItem:
			parts = append(parts, val.String())
		case StringItem:
			parts = append(parts, val.Qual.Value)
		case ListItem:
			parts = append(parts, computeCanonical(val.Items))
		}
	}
	return strings.Join(parts, "")
}

// CompareTo compares two MavenVersion objects.
func (mv MavenVersion) CompareTo(other MavenVersion) int {
	return mv.Items.CompareTo(other.Items)
}

func (mv MavenVersion) LessThan(other MavenVersion) bool {
	return mv.CompareTo(other) < 0
}

func (mv MavenVersion) GreaterThan(other MavenVersion) bool {
	return mv.CompareTo(other) > 0
}

func (mv MavenVersion) Equal(other MavenVersion) bool {
	return mv.Canonical == other.Canonical
}

func (mv MavenVersion) String() string {
	return mv.Original
}
