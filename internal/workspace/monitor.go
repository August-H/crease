package workspace

import (
	"cmp"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"crease/internal/monitor"
)

func touched(p string, events []monitor.Event) bool {
	for _, ev := range events {
		if pathWithin(p, ev.Path) {
			return true
		}
	}
	return false
}
func (w *Workspace) monitorChanges() *monitor.Response {
	sparse := w.Config("sparse")
	if sparse != w.indexSparse {
		w.monitorEpoch = ""
		w.discoveryReady = false
		w.indexSparse = sparse
		w.indexDirty = true
	}
	r, e := monitor.Query(w.Root, "changes", w.monitorEpoch, w.monitorSeq)
	if e != nil {
		if w.monitorEpoch != "" {
			w.monitorEpoch = ""
			w.indexDirty = true
		}
		w.discoveryReady = false
		return nil
	}
	return &r
}
func (w *Workspace) updateDiscovery(r *monitor.Response) error {
	if r.Full || !w.discoveryReady || touched(".creaseignore", r.Events) {
		files, e := w.discover(w.Root)
		if e != nil {
			return e
		}
		w.discovered = files
	} else if len(r.Events) > 0 {
		// Coalesce child events under dirty parents before rescanning directories.
		var singleRoot [1]string
		var roots []string
		if len(r.Events) == 1 {
			singleRoot[0] = r.Events[0].Path
			roots = singleRoot[:]
		} else {
			roots = coalesceRoots(r.Events)
		}
		sparse := w.Sparse()
		patterns := w.ignorePatterns()
		var added []string
		for _, prefix := range roots {
			target := w.Root
			if prefix != "" {
				target = filepath.Join(w.Root, filepath.FromSlash(prefix))
			}
			// A removed path has no replacement discovery entries. A symlink or
			// permission error still fails inspection instead of hiding it.
			found, e := w.discoverWith(target, sparse, patterns)
			if e != nil && !os.IsNotExist(e) {
				return e
			}
			added = append(added, found...)
		}
		if !slices.IsSorted(w.discovered) {
			sort.Strings(w.discovered)
		}
		w.discovered = applyDiscoveryDelta(w.discovered, roots, added)
	}
	if w.monitorEpoch != r.Epoch || w.monitorSeq != r.Seq || !w.discoveryReady {
		w.indexDirty = true
	}
	w.monitorEpoch = r.Epoch
	w.monitorSeq = r.Seq
	w.discoveryReady = true
	return nil
}

type pathSpan struct {
	lo, hi int
}

func pathWithin(p, prefix string) bool {
	return prefix == "" || p == prefix || (len(p) > len(prefix) && p[len(prefix)] == '/' && strings.HasPrefix(p, prefix))
}

// comparePathOrder sorts paths with '/' ordered before every other byte so all
// descendants of a directory immediately follow the directory itself.
func comparePathOrder(a, b string) int {
	n := min(len(a), len(b))
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			if a[i] == '/' {
				return -1
			}
			if b[i] == '/' {
				return 1
			}
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return cmp.Compare(len(a), len(b))
}

func coalesceRoots(events []monitor.Event) []string {
	prefixes := make([]string, len(events))
	for i, ev := range events {
		prefixes[i] = ev.Path
	}
	slices.SortFunc(prefixes, comparePathOrder)
	roots := prefixes[:0]
	for _, p := range prefixes {
		if len(roots) > 0 && pathWithin(p, roots[len(roots)-1]) {
			continue
		}
		roots = append(roots, p)
	}
	return roots
}

// gePrefixSlash reports whether s >= prefix+"/" without allocating.
func gePrefixSlash(s, prefix string) bool {
	if len(s) <= len(prefix) {
		return s > prefix
	}
	if c := strings.Compare(s[:len(prefix)], prefix); c != 0 {
		return c > 0
	}
	return s[len(prefix)] >= '/'
}

// geAfterPrefixSlash reports whether s >= prefix+"0" ('/' + 1) without allocating.
func geAfterPrefixSlash(s, prefix string) bool {
	if len(s) <= len(prefix) {
		return s > prefix
	}
	if c := strings.Compare(s[:len(prefix)], prefix); c != 0 {
		return c > 0
	}
	return s[len(prefix)] > '/'
}

func appendPrefixSpans(spans []pathSpan, discovered []string, prefix string) []pathSpan {
	i, found := slices.BinarySearch(discovered, prefix)
	next := i
	if found {
		end := i + 1
		for end < len(discovered) && discovered[end] == prefix {
			end++
		}
		spans = append(spans, pathSpan{lo: i, hi: end})
		next = end
	}
	if next >= len(discovered) || !strings.HasPrefix(discovered[next], prefix) {
		return spans
	}
	rest := discovered[next:]
	lo := sort.Search(len(rest), func(k int) bool {
		return gePrefixSlash(rest[k], prefix)
	})
	if lo >= len(rest) || !pathWithin(rest[lo], prefix) {
		return spans
	}
	hi := lo + 1 + sort.Search(len(rest)-lo-1, func(k int) bool {
		return geAfterPrefixSlash(rest[lo+1+k], prefix)
	})
	return append(spans, pathSpan{lo: next + lo, hi: next + hi})
}

func applyDiscoveryDelta(discovered, roots, added []string) []string {
	if len(discovered) > 0 {
		var single [2]pathSpan
		var spans []pathSpan
		if len(roots) == 1 {
			spans = single[:0]
		} else {
			spans = make([]pathSpan, 0, len(roots))
		}
		for _, prefix := range roots {
			if prefix == "" {
				spans = append(spans[:0], pathSpan{lo: 0, hi: len(discovered)})
				break
			}
			spans = appendPrefixSpans(spans, discovered, prefix)
		}
		if len(spans) > 0 {
			if len(spans) > 1 {
				slices.SortFunc(spans, func(a, b pathSpan) int {
					if a.lo != b.lo {
						return cmp.Compare(a.lo, b.lo)
					}
					return cmp.Compare(a.hi, b.hi)
				})
			}
			write, cursor := 0, 0
			for _, sp := range spans {
				if sp.lo > cursor {
					if write != cursor {
						copy(discovered[write:], discovered[cursor:sp.lo])
					}
					write += sp.lo - cursor
				}
				if sp.hi > cursor {
					cursor = sp.hi
				}
			}
			if cursor < len(discovered) {
				if write != cursor {
					copy(discovered[write:], discovered[cursor:])
				}
				write += len(discovered) - cursor
			}
			clear(discovered[write:])
			discovered = discovered[:write]
		}
	}
	if len(added) == 0 {
		return discovered
	}
	if len(added) > 1 {
		sort.Strings(added)
		w := 1
		for i := 1; i < len(added); i++ {
			if added[i] != added[w-1] {
				added[w] = added[i]
				w++
			}
		}
		added = added[:w]
	}
	if len(discovered) == 0 {
		return added
	}
	return mergeSortedUnique(discovered, added)
}

func mergeSortedUnique(a, b []string) []string {
	n, m := len(a), len(b)
	if cap(a) >= n+m {
		dst := a[:n+m]
		i, j, k := n-1, m-1, n+m-1
		for i >= 0 && j >= 0 {
			switch strings.Compare(dst[i], b[j]) {
			case 1:
				dst[k] = dst[i]
				i--
			case -1:
				dst[k] = b[j]
				j--
			default:
				dst[k] = dst[i]
				i--
				j--
			}
			k--
		}
		for i >= 0 {
			dst[k] = dst[i]
			i--
			k--
		}
		for j >= 0 {
			dst[k] = b[j]
			j--
			k--
		}
		if k >= 0 {
			start := k + 1
			copy(dst, dst[start:])
			clear(dst[len(dst)-start:])
			dst = dst[:len(dst)-start]
		}
		return dst
	}
	merged := make([]string, 0, n+m)
	i, j := 0, 0
	for i < n && j < m {
		switch strings.Compare(a[i], b[j]) {
		case -1:
			merged = append(merged, a[i])
			i++
		case 1:
			merged = append(merged, b[j])
			j++
		default:
			merged = append(merged, a[i])
			i++
			j++
		}
	}
	merged = append(merged, a[i:]...)
	merged = append(merged, b[j:]...)
	return merged
}

// eventSet makes matching candidate paths proportional to path depth instead
// of the number of journal events during large directory updates.
func eventSet(r *monitor.Response) map[string]bool {
	out := map[string]bool{}
	if r != nil {
		for _, ev := range r.Events {
			out[ev.Path] = true
		}
	}
	return out
}
func candidate(p string, dirty map[string]bool) bool {
	for {
		if dirty[p] {
			return true
		}
		if p == "" {
			return false
		}
		p = path.Dir(p)
		if p == "." {
			p = ""
		}
	}
}
