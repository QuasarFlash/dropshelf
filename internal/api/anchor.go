package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"
)

// An anchor is the pin a comment is placed with (design 2026-10-24 section 5.2). The pin script writes
// it inside the drop's page, where the drop's own JavaScript could have written it instead, so the
// server checks its shape and sizes and stores it as given: it never interprets the selector. A pin
// can also be placed without a viewer, by naming the element (design 2026-11-20 part 2): that one
// has no box and no width.
const (
	anchorMaxPathBytes     = 1024
	anchorMaxSelectorBytes = 512
	anchorMaxTextRunes     = 200
	anchorMaxPixels        = 10_000_000
	anchorMaxWidth         = 10000
	anchorMaxSpots         = 8
	// Allow each spot its full path, selector, text and geometry. addComment's reader
	// allows for JSON escaping on top of this.
	anchorMaxBytes = anchorMaxSpots * 4096
)

var anchorTag = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

type anchorBox struct {
	X *float64 `json:"x"`
	Y *float64 `json:"y"`
	W *float64 `json:"w"`
	H *float64 `json:"h"`
}

// anchorPoint is where in the element the click landed, as shares of its width and height, so the
// pin sits on that spot again while the element changes size. Optional: a pin without it sits in the
// element's top right corner.
type anchorPoint struct {
	X *float64 `json:"x"`
	Y *float64 `json:"y"`
}

// The first spot stays at the top level so a client that reads one pin can still find it.
type anchorShape struct {
	anchorSpot
	Additional additionalSpots `json:"additional,omitempty"`
}

type anchorSpot struct {
	Path     *string      `json:"path"`
	Selector *string      `json:"selector"`
	Tag      *string      `json:"tag"`
	Text     *string      `json:"text"`
	Box      *anchorBox   `json:"box,omitempty"`
	Width    *int         `json:"width,omitempty"`
	Point    *anchorPoint `json:"point,omitempty"`
}

var errAnchor = errors.New("invalid anchor")

type additionalSpots []anchorSpot

// If present, additional must be a non-empty array. Stop at the limit before
// allocating a spot for every entry in a malformed request.
func (s *additionalSpots) UnmarshalJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') || !dec.More() || len(*s) != 0 {
		return errAnchor
	}
	for dec.More() {
		var spot anchorSpot
		if len(*s) >= anchorMaxSpots-1 || dec.Decode(&spot) != nil {
			return errAnchor
		}
		*s = append(*s, spot)
	}
	return nil
}

// hasControl reports any character below U+0020, or U+007F. An anchor's strings are a path, a
// selector, a tag and collapsed text, so none of them has a reason to carry a newline either.
func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

func (a anchorSpot) valid() bool {
	if a.Path == nil || a.Selector == nil || a.Tag == nil || a.Text == nil {
		return false
	}
	// Where the element was and how wide the frame was come from a viewer, together. A pin placed
	// without one, by naming the element, has neither. Nothing places a pin from them.
	if (a.Box == nil) != (a.Width == nil) {
		return false
	}
	b := a.Box
	if b != nil && (b.X == nil || b.Y == nil || b.W == nil || b.H == nil) {
		return false
	}
	share := func(v float64) bool { return !math.IsNaN(v) && v >= 0 && v <= 1 }
	pixels := func(v float64) bool { return !math.IsNaN(v) && v >= 0 && v <= anchorMaxPixels }
	if pt := a.Point; pt != nil && (pt.X == nil || pt.Y == nil || !share(*pt.X) || !share(*pt.Y)) {
		return false
	}
	switch {
	// The page key is a pathname, so it starts at the root.
	case !strings.HasPrefix(*a.Path, "/") || len(*a.Path) > anchorMaxPathBytes,
		*a.Selector == "" || len(*a.Selector) > anchorMaxSelectorBytes,
		!anchorTag.MatchString(*a.Tag),
		utf8.RuneCountInString(*a.Text) > anchorMaxTextRunes,
		hasControl(*a.Path) || hasControl(*a.Selector) || hasControl(*a.Text),
		b != nil && (!share(*b.X) || !share(*b.W) || !pixels(*b.Y) || !pixels(*b.H)),
		a.Width != nil && (*a.Width < 1 || *a.Width > anchorMaxWidth):
		return false
	}
	return true
}

// validateAnchor checks each spot and returns the group as canonical JSON.
func validateAnchor(raw json.RawMessage) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var a anchorShape
	if err := dec.Decode(&a); err != nil || dec.More() {
		return nil, errAnchor
	}
	// A single pin has always accepted missing text as an empty string.
	if len(a.Additional) == 0 && a.Text == nil {
		a.Text = new(string)
	}
	if !a.valid() {
		return nil, errAnchor
	}
	seen := map[string]bool{*a.Selector: true}
	for _, spot := range a.Additional {
		if !spot.valid() || *spot.Path != *a.Path || seen[*spot.Selector] {
			return nil, errAnchor
		}
		seen[*spot.Selector] = true
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	// A selector is full of '>', which HTML escaping would triple in size for nothing.
	enc.SetEscapeHTML(false)
	if err := enc.Encode(a); err != nil {
		return nil, err
	}
	return json.RawMessage(bytes.TrimSpace(out.Bytes())), nil
}
