package diff

import (
	"bytes"
	"errors"
	"strings"
	"unicode/utf8"
)

// TextHunks splits a text change at every unchanged line. Nearby edits can
// share context in a normal unified diff but remain independently selectable.
type TextHunks struct {
	base    []string
	changes []edit
}

func SplitHunks(before, after []byte) (*TextHunks, error) {
	for _, data := range [][]byte{before, after} {
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return nil, errors.New("hunks require UTF-8 text without NUL bytes")
		}
	}
	base := lines(before)
	changes, err := edits(base, lines(after))
	if err != nil {
		return nil, err
	}
	return &TextHunks{base, changes}, nil
}

// Patches returns standalone diffs relative to the same base. Each patch
// describes exactly what choosing just that edit would commit.
func (h *TextHunks) Patches() ([]string, error) {
	patches := make([]string, len(h.changes))
	size := 0
	for i := range h.changes {
		var out strings.Builder
		emitHunks(&out, h.base, nil, h.changes[i:i+1])
		size += out.Len()
		if size > 4<<20 {
			return nil, errors.New("hunks exceed 4 MiB output limit")
		}
		patches[i] = out.String()
	}
	return patches, nil
}

func (h *TextHunks) Select(selected map[int]bool) []byte {
	var out bytes.Buffer
	pos := 0
	for i, e := range h.changes {
		if selected[i] {
			for _, line := range h.base[pos:e.start] {
				out.WriteString(line)
			}
			for _, line := range e.lines {
				out.WriteString(line)
			}
			pos = e.end
		}
	}
	for _, line := range h.base[pos:] {
		out.WriteString(line)
	}
	return out.Bytes()
}
