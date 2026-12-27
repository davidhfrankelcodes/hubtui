// Package textedit replaces spans of a file and leaves every other byte
// alone. The parsers that find image references report the spans.
package textedit

import (
	"bytes"
	"cmp"
	"slices"
)

// Edit replaces src[Start:End], which must still read Old, with New.
type Edit struct {
	Start, End int
	Old, New   string
}

// Apply applies edits to src in any order. An edit without a span
// (Start < 0), that overlaps an earlier one, or whose span no longer reads
// Old is skipped; the result reports how many were applied.
func Apply(src []byte, edits []Edit) ([]byte, int) {
	sorted := slices.Clone(edits)
	slices.SortStableFunc(sorted, func(a, b Edit) int { return cmp.Compare(a.Start, b.Start) })

	var out bytes.Buffer
	pos, applied := 0, 0
	for _, e := range sorted {
		if e.Start < pos || e.End < e.Start || e.End > len(src) || string(src[e.Start:e.End]) != e.Old {
			continue
		}
		out.Write(src[pos:e.Start])
		out.WriteString(e.New)
		pos = e.End
		applied++
	}
	out.Write(src[pos:])
	return out.Bytes(), applied
}
