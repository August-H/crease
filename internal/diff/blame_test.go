package diff

import "testing"

func TestBlameParentRegion(t *testing.T) {
	for _, tc := range []struct {
		old, new           string
		start, end, lo, hi int
		changed            bool
	}{
		{"abc", "ac", 0, 1, 0, 1, false},
		{"abc", "ac", 1, 2, 2, 3, false},
		{"abc", "ac", 0, 2, 0, 3, true},
		{"abc", "aXYc", 2, 3, 1, 2, true},
		{"abc", "aXYc", 2, 4, 1, 3, true},
		{"abc", "aXYc", 0, 2, 0, 2, true},
		{"abc", "abXc", 2, 3, 2, 2, true},
		{"abc", "abXc", 3, 4, 2, 3, false},
		{"abcde", "XacYe", 1, 5, 0, 5, true},
	} {
		split := func(s string) []string {
			var out []string
			for _, r := range s {
				out = append(out, string(r))
			}
			return out
		}
		changes, err := LineChanges(split(tc.old), split(tc.new))
		if err != nil {
			t.Fatal(err)
		}
		if lo, hi, changed := ParentRegion(changes, tc.start, tc.end); lo != tc.lo || hi != tc.hi || changed != tc.changed {
			t.Errorf("%+v: got %d,%d %v", tc, lo, hi, changed)
		}
	}
}
