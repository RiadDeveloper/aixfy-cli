package resolver

import (
	"fmt"
	"strings"
)

// Restriction represents a single bounded range like [1.0, 2.0).
type Restriction struct {
	LowerBound     *MavenVersion
	LowerInclusive bool
	UpperBound     *MavenVersion
	UpperInclusive bool
}

func (r Restriction) Contains(version MavenVersion) bool {
	if r.LowerBound != nil {
		cmp := version.CompareTo(*r.LowerBound)
		if cmp < 0 {
			return false
		}
		if cmp == 0 && !r.LowerInclusive {
			return false
		}
	}
	if r.UpperBound != nil {
		cmp := version.CompareTo(*r.UpperBound)
		if cmp > 0 {
			return false
		}
		if cmp == 0 && !r.UpperInclusive {
			return false
		}
	}
	return true
}

func (r Restriction) Intersect(other Restriction) *Restriction {
	var newLower *MavenVersion
	var newLowerInclusive bool

	if r.LowerBound == nil {
		newLower = other.LowerBound
		newLowerInclusive = other.LowerInclusive
	} else if other.LowerBound == nil {
		newLower = r.LowerBound
		newLowerInclusive = r.LowerInclusive
	} else {
		cmp := r.LowerBound.CompareTo(*other.LowerBound)
		if cmp > 0 {
			newLower = r.LowerBound
			newLowerInclusive = r.LowerInclusive
		} else if cmp < 0 {
			newLower = other.LowerBound
			newLowerInclusive = other.LowerInclusive
		} else {
			newLower = r.LowerBound
			newLowerInclusive = r.LowerInclusive && other.LowerInclusive
		}
	}

	var newUpper *MavenVersion
	var newUpperInclusive bool

	if r.UpperBound == nil {
		newUpper = other.UpperBound
		newUpperInclusive = other.UpperInclusive
	} else if other.UpperBound == nil {
		newUpper = r.UpperBound
		newUpperInclusive = r.UpperInclusive
	} else {
		cmp := r.UpperBound.CompareTo(*other.UpperBound)
		if cmp < 0 {
			newUpper = r.UpperBound
			newUpperInclusive = r.UpperInclusive
		} else if cmp > 0 {
			newUpper = other.UpperBound
			newUpperInclusive = other.UpperInclusive
		} else {
			newUpper = r.UpperBound
			newUpperInclusive = r.UpperInclusive && other.UpperInclusive
		}
	}

	// Validate bounds
	if newLower != nil && newUpper != nil {
		cmp := newLower.CompareTo(*newUpper)
		if cmp > 0 {
			return nil
		}
		if cmp == 0 && (!newLowerInclusive || !newUpperInclusive) {
			return nil
		}
	}

	return &Restriction{
		LowerBound:     newLower,
		LowerInclusive: newLowerInclusive,
		UpperBound:     newUpper,
		UpperInclusive: newUpperInclusive,
	}
}

func (r Restriction) String() string {
	var sb strings.Builder
	if r.LowerInclusive {
		sb.WriteString("[")
	} else {
		sb.WriteString("(")
	}

	if r.LowerBound != nil && r.UpperBound != nil && r.LowerBound.Canonical == r.UpperBound.Canonical {
		sb.WriteString(r.LowerBound.String())
	} else {
		if r.LowerBound != nil {
			sb.WriteString(r.LowerBound.String())
		}
		sb.WriteString(",")
		if r.UpperBound != nil {
			sb.WriteString(r.UpperBound.String())
		}
	}

	if r.UpperInclusive {
		sb.WriteString("]")
	} else {
		sb.WriteString(")")
	}
	return sb.String()
}

// VersionRange defines range matching behavior.
type VersionRange interface {
	Contains(version MavenVersion) bool
	IsSoft() bool
	Intersect(other VersionRange) VersionRange
	SelectBest(available []MavenVersion) *MavenVersion
	String() string
}

// SoftRequirement represents a simple recommended version (e.g. 1.0)
type SoftRequirement struct {
	Version MavenVersion
}

func (s SoftRequirement) Contains(version MavenVersion) bool {
	return version.Equal(s.Version)
}

func (s SoftRequirement) IsSoft() bool { return true }

func (s SoftRequirement) Intersect(other VersionRange) VersionRange {
	if other.IsSoft() {
		oSoft := other.(SoftRequirement)
		if s.Version.GreaterThan(oSoft.Version) {
			return s
		}
		return oSoft
	}
	// Hard requirements beat soft requirements, but only when the soft
	// version is actually contained in the hard range — otherwise the
	// intersection is empty, not the hard range.
	if other.Contains(s.Version) {
		return s
	}
	return nil
}

func (s SoftRequirement) SelectBest(available []MavenVersion) *MavenVersion {
	for _, av := range available {
		if s.Contains(av) {
			return &av
		}
	}
	return nil
}

func (s SoftRequirement) String() string {
	return s.Version.String()
}

// HardRequirement represents a bracketed range with a single restriction (e.g. [1.0, 2.0))
type HardRequirement struct {
	Restr Restriction
}

func (h HardRequirement) Contains(version MavenVersion) bool {
	return h.Restr.Contains(version)
}

func (h HardRequirement) IsSoft() bool { return false }

func (h HardRequirement) Intersect(other VersionRange) VersionRange {
	switch o := other.(type) {
	case SoftRequirement:
		if h.Contains(o.Version) {
			return o
		}
		// The soft version is outside this range: empty intersection.
		return nil
	case HardRequirement:
		intersection := h.Restr.Intersect(o.Restr)
		if intersection == nil {
			return nil
		}
		return HardRequirement{Restr: *intersection}
	case MultiRange:
		return o.Intersect(h)
	}
	return nil
}

func (h HardRequirement) SelectBest(available []MavenVersion) *MavenVersion {
	var best *MavenVersion
	for _, av := range available {
		if h.Contains(av) {
			if best == nil || av.GreaterThan(*best) {
				temp := av
				best = &temp
			}
		}
	}
	return best
}

func (h HardRequirement) String() string {
	return h.Restr.String()
}

// MultiRange represents a union of multiple restrictions (e.g. (,1.0],[1.2,))
type MultiRange struct {
	Restrictions []Restriction
}

func (m MultiRange) Contains(version MavenVersion) bool {
	for _, r := range m.Restrictions {
		if r.Contains(version) {
			return true
		}
	}
	return false
}

func (m MultiRange) IsSoft() bool { return false }

func (m MultiRange) Intersect(other VersionRange) VersionRange {
	switch o := other.(type) {
	case SoftRequirement:
		if m.Contains(o.Version) {
			return o
		}
		// The soft version is in none of the ranges: empty intersection.
		return nil
	case HardRequirement:
		var intersections []Restriction
		for _, r := range m.Restrictions {
			intersection := r.Intersect(o.Restr)
			if intersection != nil {
				intersections = append(intersections, *intersection)
			}
		}
		if len(intersections) == 0 {
			return nil
		}
		if len(intersections) == 1 {
			return HardRequirement{Restr: intersections[0]}
		}
		return MultiRange{Restrictions: intersections}
	case MultiRange:
		var intersections []Restriction
		for _, r1 := range m.Restrictions {
			for _, r2 := range o.Restrictions {
				intersection := r1.Intersect(r2)
				if intersection != nil {
					intersections = append(intersections, *intersection)
				}
			}
		}
		if len(intersections) == 0 {
			return nil
		}
		if len(intersections) == 1 {
			return HardRequirement{Restr: intersections[0]}
		}
		return MultiRange{Restrictions: intersections}
	}
	return nil
}

func (m MultiRange) SelectBest(available []MavenVersion) *MavenVersion {
	var best *MavenVersion
	for _, av := range available {
		if m.Contains(av) {
			if best == nil || av.GreaterThan(*best) {
				temp := av
				best = &temp
			}
		}
	}
	return best
}

func (m MultiRange) String() string {
	var sb strings.Builder
	for idx, r := range m.Restrictions {
		if idx > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(r.String())
	}
	return sb.String()
}

// ParseVersionRange parses a version range string.
func ParseVersionRange(spec string) (VersionRange, error) {
	trimmed := strings.TrimSpace(spec)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("empty version range")
	}

	if !strings.HasPrefix(trimmed, "[") && !strings.HasPrefix(trimmed, "(") {
		return SoftRequirement{Version: ParseMavenVersion(trimmed)}, nil
	}

	var restrictions []Restriction
	remaining := trimmed

	for len(remaining) > 0 {
		// A space after the comma separating two ranges ("(,1.0],
		// [1.2,)") used to leak into the next restriction, which was
		// then misparsed (" [1.2,)" read as "([1.2,)").
		remaining = strings.TrimSpace(remaining)
		if len(remaining) == 0 {
			break
		}
		closeBracket := strings.Index(remaining, "]")
		closeParen := strings.Index(remaining, ")")

		var endIndex int
		if closeBracket == -1 && closeParen == -1 {
			return nil, fmt.Errorf("unclosed range in spec: %s", spec)
		} else if closeBracket == -1 {
			endIndex = closeParen
		} else if closeParen == -1 {
			endIndex = closeBracket
		} else {
			if closeBracket < closeParen {
				endIndex = closeBracket
			} else {
				endIndex = closeParen
			}
		}

		rangeStr := remaining[:endIndex+1]
		rest, err := parseRestriction(rangeStr, spec)
		if err != nil {
			return nil, err
		}
		restrictions = append(restrictions, *rest)

		remaining = remaining[endIndex+1:]
		if strings.HasPrefix(remaining, ",") {
			remaining = remaining[1:]
		}
	}

	if len(restrictions) == 0 {
		return nil, fmt.Errorf("no valid ranges found in: %s", spec)
	}

	if len(restrictions) == 1 {
		return HardRequirement{Restr: restrictions[0]}, nil
	}

	return MultiRange{Restrictions: restrictions}, nil
}

func parseRestriction(rangeStr string, original string) (*Restriction, error) {
	lowerInclusive := strings.HasPrefix(rangeStr, "[")
	upperInclusive := strings.HasSuffix(rangeStr, "]")

	inner := rangeStr[1 : len(rangeStr)-1]

	if !strings.Contains(inner, ",") {
		if !lowerInclusive || !upperInclusive {
			return nil, fmt.Errorf("exact version must use [] brackets: %s in %s", rangeStr, original)
		}
		// "[]" is not an exact range over an empty version.
		if strings.TrimSpace(inner) == "" {
			return nil, fmt.Errorf("empty version in exact range: %s in %s", rangeStr, original)
		}
		version := ParseMavenVersion(inner)
		return &Restriction{
			LowerBound:     &version,
			LowerInclusive: true,
			UpperBound:     &version,
			UpperInclusive: true,
		}, nil
	}

	commaIdx := strings.Index(inner, ",")
	lowerStr := strings.TrimSpace(inner[:commaIdx])
	upperStr := strings.TrimSpace(inner[commaIdx+1:])

	// R2-R10: a single restriction has exactly one comma.
	// [1.0,2.0,3.0] used to split on the first comma only, so the
	// upper bound became "2.0,3.0" — and ParseMavenVersion
	// swallows that leniently — so the malformed range resolved
	// silently. Reject it. (A genuine multi-range like
	// "(,1.0],[2.0,3.0)" never reaches here with two commas: the
	// outer loop extracts each bracketed restriction first.)
	if strings.Contains(upperStr, ",") {
		return nil, fmt.Errorf("malformed range with multiple commas: %s in %s", rangeStr, original)
	}

	// "[,]" (or "(,)") has no bound at all: an unbounded restriction
	// whose Contains is true for every version.
	if lowerStr == "" && upperStr == "" {
		return nil, fmt.Errorf("range with no bounds: %s in %s", rangeStr, original)
	}

	var lowerBound *MavenVersion
	if len(lowerStr) > 0 {
		v := ParseMavenVersion(lowerStr)
		lowerBound = &v
	}

	var upperBound *MavenVersion
	if len(upperStr) > 0 {
		v := ParseMavenVersion(upperStr)
		upperBound = &v
	}

	if lowerBound != nil && upperBound != nil {
		if lowerBound.GreaterThan(*upperBound) {
			return nil, fmt.Errorf("lower bound exceeds upper bound: %s in %s", rangeStr, original)
		}
	}

	return &Restriction{
		LowerBound:     lowerBound,
		LowerInclusive: lowerInclusive,
		UpperBound:     upperBound,
		UpperInclusive: upperInclusive,
	}, nil
}
