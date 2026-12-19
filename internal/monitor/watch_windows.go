//go:build windows

package monitor

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type entryMeta struct {
	isDir   bool
	size    int64
	modNano int64
	mode    fs.FileMode
}

// windowsWatcher polls workspace metadata without holding open directory handles,
// avoiding Windows directory-rename and cleanup sharing violations.
type windowsWatcher struct {
	root string
	seen map[string]entryMeta
}

func newWatcher(root string) (watcher, error) {
	return &windowsWatcher{root: root, seen: map[string]entryMeta{}}, nil
}

func (w *windowsWatcher) Name() string { return "poll-windows" }
func (w *windowsWatcher) Close()       {}

func (w *windowsWatcher) scan() (map[string]entryMeta, error) {
	info, err := os.Lstat(w.root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, os.ErrInvalid
	}
	out := map[string]entryMeta{}
	err = filepath.WalkDir(w.root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) {
				return nil
			}
			return walkErr
		}
		if p == w.root {
			return nil
		}
		rel, err := filepath.Rel(w.root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == ".crease" || strings.HasPrefix(rel, ".crease/") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if excluded(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		st, err := os.Lstat(p)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			out[rel] = entryMeta{isDir: false, size: st.Size(), modNano: st.ModTime().UnixNano(), mode: st.Mode()}
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		out[rel] = entryMeta{
			isDir:   st.IsDir(),
			size:    st.Size(),
			modNano: st.ModTime().UnixNano(),
			mode:    st.Mode(),
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (w *windowsWatcher) Refresh(prefix string) error {
	if prefix != "" {
		if err := safePrefix(w.root, prefix); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if len(w.seen) == 0 && prefix == "" {
		cur, err := w.scan()
		if err != nil {
			return err
		}
		w.seen = cur
	}
	return nil
}

func (w *windowsWatcher) Drain() ([]Event, error) {
	cur, err := w.scan()
	if err != nil {
		return nil, err
	}
	changed := map[string]bool{}
	for p, meta := range cur {
		old, ok := w.seen[p]
		if !ok || old != meta {
			changed[p] = meta.isDir || (ok && old.isDir)
		}
	}
	for p, old := range w.seen {
		if _, ok := cur[p]; !ok {
			changed[p] = old.isDir
		}
	}
	w.seen = cur
	if len(changed) == 0 {
		return nil, nil
	}
	paths := make([]string, 0, len(changed))
	for p := range changed {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	events := make([]Event, 0, len(paths))
	for _, p := range paths {
		events = append(events, Event{Path: p, Tree: changed[p]})
	}
	return events, nil
}
