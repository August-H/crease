package diff

import (
	"bytes"
	"errors"
	"unicode/utf8"
)

// SourceLines keeps line endings so that changing the final newline counts as
// an edit. Bound the index independently of the blob size for newline-heavy data.
func SourceLines(data []byte) ([]string, error) {
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return nil, errors.New("blame requires UTF-8 text without NUL bytes")
	}
	if bytes.Count(data, []byte{'\n'}) > 250000 {
		return nil, errors.New("blame exceeds source line limit")
	}
	return lines(data), nil
}

// LineChange uses zero-based half-open intervals in the parent and child.
type LineChange struct{ OldStart, OldEnd, Start, End int }

func LineChanges(parent, child []string) ([]LineChange, error) {
	es, err := edits(parent, child)
	if err != nil {
		return nil, err
	}
	changes := make([]LineChange, 0, len(es))
	delta := 0
	for _, e := range es {
		start := e.start + delta
		end := start + len(e.lines)
		changes = append(changes, LineChange{e.start, e.end, start, end})
		delta = end - e.end
	}
	return changes, nil
}

// ParentRegion traces a nonempty child interval back through edits. Include
// the whole replaced block for overlapping edits, but ignore pure deletions
// exactly at either boundary. A pure insertion can have an empty predecessor.
func ParentRegion(changes []LineChange, start, end int) (int, int, bool) {
	left, right := start, end
	changed := false
	for _, c := range changes {
		if c.Start >= end {
			break
		}
		delta := (c.OldEnd - c.OldStart) - (c.End - c.Start)
		if c.End <= start {
			left += delta
			right += delta
			continue
		}
		changed = true
		if c.Start <= start {
			left = c.OldStart
		}
		if c.End >= end {
			right = c.OldEnd
			break
		}
		right += delta
	}
	return left, right, changed
}
