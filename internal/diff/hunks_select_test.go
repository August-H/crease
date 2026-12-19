package diff

import (
	"strings"
	"testing"
)

func TestHunksSelectIndependentEdits(t *testing.T) {
	for _, tc := range []struct{ before, after string }{
		{"", "first\n"},
		{"last", ""},
		{"same", "same"},
		{"a\nb\nc\n", "a\nx\nb\nc"},
		{"a\nb\na\nb\na\nb\n", "b\na\nb\na\nb\na\n"},
		{"one\r\nkeep\r\nthree", "雪\r\nkeep\r\nend\r\n"},
	} {
		h, err := SplitHunks([]byte(tc.before), []byte(tc.after))
		if err != nil {
			t.Fatal(err)
		}
		patches, err := h.Patches()
		if err != nil {
			t.Fatal(err)
		}
		if got := string(h.Select(nil)); got != tc.before {
			t.Fatalf("no selection gave %q", got)
		}
		all := map[int]bool{}
		for i, patch := range patches {
			all[i] = true
			one := h.Select(map[int]bool{i: true})
			// Re-diffing just this selection must produce the displayed patch.
			review, err := SplitHunks([]byte(tc.before), one)
			if err != nil {
				t.Fatal(err)
			}
			got, err := review.Patches()
			if err != nil || strings.Join(got, "") != patch {
				t.Fatalf("single edit: %q vs %q (%v)", got, patch, err)
			}
		}
		if got := string(h.Select(all)); got != tc.after {
			t.Fatalf("full selection gave %q, want %q", got, tc.after)
		}
	}
}
