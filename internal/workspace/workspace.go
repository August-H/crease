package workspace

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"crease/internal/metadata"
	"crease/internal/model"
	"crease/internal/objectstore"
)

const schema = taskSchema + `
CREATE TABLE IF NOT EXISTS config (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS branches (name TEXT PRIMARY KEY, head TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS tracked (path TEXT PRIMARY KEY);
CREATE TABLE IF NOT EXISTS checkpoints (id INTEGER PRIMARY KEY AUTOINCREMENT, info BLOB NOT NULL, snapshot TEXT NOT NULL, tracking BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS remote_refs (name TEXT PRIMARY KEY, head TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS fetched_heads (head TEXT PRIMARY KEY, full INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS movements (id INTEGER PRIMARY KEY, branch TEXT NOT NULL, old TEXT, head TEXT, time TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS file_cache (path TEXT PRIMARY KEY, stamp TEXT NOT NULL, id TEXT NOT NULL, mode TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS workspace_revision (id INTEGER PRIMARY KEY, generation INTEGER NOT NULL);
INSERT OR IGNORE INTO workspace_revision VALUES (1,0);
CREATE TRIGGER IF NOT EXISTS tracked_insert AFTER INSERT ON tracked BEGIN UPDATE workspace_revision SET generation=generation+1 WHERE id=1; END;
CREATE TRIGGER IF NOT EXISTS tracked_delete AFTER DELETE ON tracked BEGIN UPDATE workspace_revision SET generation=generation+1 WHERE id=1; END;
`

type Workspace struct {
	Root                string
	DB                  *sql.DB
	Store               objectstore.Store
	lock                *os.File
	cache               map[string]cacheEntry
	indexDirty          bool
	indexLoaded         bool
	indexGeneration     int64
	trackedCache        []string
	discovered          []string
	discoveryReady      bool
	monitorEpoch        string
	monitorSeq          uint64
	indexSparse         string
	baseID              string
	base                objectstore.Snapshot
	afterJournal        func() error
	afterRemove         func() error
	afterWrite          func(string) error
	beforeRemoveJournal func() error
}
type cacheEntry struct {
	stamp, id, mode string
	deleted         bool
}
type Change struct {
	Code string
	Path string
}
type Journal struct {
	Landing    bool                 `json:"landing,omitempty"`
	Checkpoint int64                `json:"checkpoint,omitempty"`
	From       objectstore.Snapshot `json:"from"`
	To         objectstore.Snapshot `json:"to"`
	Full       objectstore.Snapshot `json:"full"`
	Branch     string               `json:"branch"`
	Head       string               `json:"head"`
	Move       bool                 `json:"move"`
	Sparse     []string             `json:"sparse"`
	Merge      *MergeState          `json:"merge,omitempty"`
}
type MergeState struct {
	Branch, Head, Other, Ref string
	Pending                  string
	Sparse                   []string
	// Original conflict paths, even after manual edits. Absent in older workspaces.
	Conflicts []string `json:",omitempty"`
}

func (w *Workspace) validateMergeState(m MergeState) error {
	if !model.ValidRef(m.Branch) || !model.ValidID(m.Head) || !model.ValidID(m.Other) || !model.ValidID(m.Pending) {
		return errors.New("invalid pending merge")
	}
	for _, p := range m.Sparse {
		if !model.ValidPath(p) {
			return errors.New("invalid pending merge")
		}
	}
	for _, p := range m.Conflicts {
		if !model.ValidPath(p) {
			return errors.New("invalid pending merge")
		}
	}
	c, e := w.Store.Commit(m.Pending)
	if e != nil {
		return fmt.Errorf("invalid pending merge: %w", e)
	}
	if len(c.Parents) != 2 || c.Parents[0] != m.Head || c.Parents[1] != m.Other {
		return errors.New("invalid pending merge")
	}
	if _, e = w.Store.Snapshot(m.Pending); e != nil {
		return fmt.Errorf("invalid pending merge: %w", e)
	}
	return nil
}

func (w *Workspace) MergeState() (*MergeState, error) {
	file := filepath.Join(w.Root, ".crease", "merge.json")
	st, e := os.Lstat(file)
	if os.IsNotExist(e) {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("invalid pending merge")
	}
	b, e := os.ReadFile(file)
	if e != nil {
		return nil, e
	}
	var m MergeState
	if e = json.Unmarshal(b, &m); e != nil {
		return nil, e
	}
	if e = w.validateMergeState(m); e != nil {
		return nil, e
	}
	return &m, nil
}
func (w *Workspace) BeginMerge(m MergeState) error {
	if e := w.Ready(); e != nil {
		return e
	}
	if old, e := w.MergeState(); e != nil {
		return e
	} else if old != nil {
		return errors.New("a merge is already pending")
	}
	if e := w.validateMergeState(m); e != nil {
		return e
	}
	if e := w.Store.Flush(); e != nil {
		return e
	}
	b, e := json.Marshal(m)
	if e != nil {
		return e
	}
	return objectstore.Atomic(filepath.Join(w.Root, ".crease", "merge.json"), b, 0600)
}
func (w *Workspace) ClearMerge() error {
	e := os.Remove(filepath.Join(w.Root, ".crease", "merge.json"))
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	return objectstore.SyncDir(filepath.Join(w.Root, ".crease"))
}
func (w *Workspace) AbortMerge() error {
	if e := w.Ready(); e != nil {
		return e
	}
	m, e := w.MergeState()
	if e != nil {
		return e
	}
	if m == nil {
		return errors.New("no merge is pending")
	}
	if m.Branch != w.Branch() {
		return errors.New("pending merge belongs to a different branch")
	}
	head, e := w.Head()
	if e != nil {
		return e
	}
	if m.Head != head {
		return errors.New("branch changed during pending merge")
	}
	if e = w.Checkout(m.Branch, m.Head, false, true, m.Sparse); e != nil {
		return e
	}
	return w.ClearMerge()
}

func Init(dir string) (*Workspace, error) {
	abs, e := filepath.Abs(dir)
	if e != nil {
		return nil, e
	}
	meta := filepath.Join(abs, ".crease")
	if _, e = os.Lstat(meta); !os.IsNotExist(e) {
		return nil, errors.New("repository already exists or metadata cannot be accessed")
	}
	if e = os.MkdirAll(abs, 0755); e != nil {
		return nil, e
	}
	if e = os.Mkdir(meta, 0700); e != nil {
		return nil, e
	}
	w, e := open(abs)
	if e != nil {
		return nil, e
	}
	if _, e = w.DB.Exec(`INSERT INTO config VALUES ('branch','main'); INSERT INTO config VALUES ('sparse','[]'); INSERT INTO branches VALUES ('main','')`); e != nil {
		w.Close()
		return nil, e
	}
	return w, nil
}
func Find(dir string) (*Workspace, error) {
	abs, e := filepath.Abs(dir)
	if e != nil {
		return nil, e
	}
	for {
		meta := filepath.Join(abs, ".crease")
		if st, e := os.Lstat(meta); e == nil {
			if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
				return nil, errors.New("invalid metadata directory")
			}
			// The user's SSH trust settings also live in ~/.crease. Only a
			// workspace database identifies a repository; discovery must not
			// create one in a directory that merely holds client settings.
			if state, e := os.Lstat(filepath.Join(meta, "state.db")); e == nil {
				if !state.Mode().IsRegular() {
					return nil, fmt.Errorf("invalid workspace database at %s", meta)
				}
				w, e := open(abs)
				if e != nil {
					return nil, e
				}
				if _, e = w.Head(); e != nil {
					w.Close()
					return nil, e
				}
				return w, nil
			} else if !os.IsNotExist(e) {
				return nil, e
			}
		} else if !os.IsNotExist(e) {
			return nil, e
		}
		parent := filepath.Dir(abs)
		if parent == abs {
			return nil, errors.New("not inside a Crease repository; run crease init in your project directory")
		}
		abs = parent
	}
}

var ErrBusy = errors.New("another Crease command is using this workspace")

func open(root string) (*Workspace, error) {
	meta := filepath.Join(root, ".crease")
	f, e := os.OpenFile(filepath.Join(meta, "lock"), os.O_CREATE|os.O_RDWR, 0600)
	if e != nil {
		return nil, e
	}
	if e = lockFile(f); e != nil {
		f.Close()
		return nil, ErrBusy
	}
	db, e := metadata.Open(filepath.Join(meta, "state.db"), schema)
	if e != nil {
		f.Close()
		return nil, e
	}
	w := &Workspace{Root: root, DB: db, Store: objectstore.New(filepath.Join(meta, "objects")), lock: f, cache: map[string]cacheEntry{}, indexGeneration: -1}
	return w, nil
}
func (w *Workspace) Close() {
	// The workspace index is a disposable hint. Reference and object durability
	// is established by their own publication paths, never by this cache.
	_ = w.Store.Flush()
	if w.indexDirty {
		_ = w.saveIndex()
	}
	w.DB.Close()
	unlockFile(w.lock)
	w.lock.Close()
}
func (w *Workspace) Config(k string) string {
	var v string
	_ = w.DB.QueryRow(`SELECT value FROM config WHERE key=?`, k).Scan(&v)
	return v
}
func (w *Workspace) SetConfig(k, v string) error {
	if k == "remote" && w.Config(k) != v {
		tx, e := w.DB.Begin()
		if e != nil {
			return e
		}
		defer tx.Rollback()
		if _, e = tx.Exec(`DELETE FROM remote_refs; DELETE FROM fetched_heads`); e != nil {
			return e
		}
		if _, e = tx.Exec(`INSERT INTO config VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v); e != nil {
			return e
		}
		return tx.Commit()
	}
	_, e := w.DB.Exec(`INSERT INTO config VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, k, v)
	return e
}
func (w *Workspace) Branch() string { return w.Config("branch") }
func (w *Workspace) Head() (string, error) {
	var branch string
	e := w.DB.QueryRow(`SELECT value FROM config WHERE key='branch'`).Scan(&branch)
	if errors.Is(e, sql.ErrNoRows) || e == nil && !model.ValidRef(branch) {
		return "", fmt.Errorf("metadata at %s has no valid current branch; run crease init in your project directory", filepath.Join(w.Root, ".crease"))
	}
	if e != nil {
		return "", fmt.Errorf("read current branch: %w", e)
	}
	head, e := objectstore.Ref(w.DB, branch)
	if errors.Is(e, sql.ErrNoRows) {
		return "", fmt.Errorf("current branch %q is missing from repository metadata at %s", branch, filepath.Join(w.Root, ".crease"))
	}
	return head, e
}
func (w *Workspace) Sparse() []string {
	var p []string
	_ = json.Unmarshal([]byte(w.Config("sparse")), &p)
	return p
}
func Selected(p string, prefixes []string) bool {
	if len(prefixes) == 0 {
		return true
	}
	for _, s := range prefixes {
		if p == s || strings.HasPrefix(p, s+"/") {
			return true
		}
	}
	return false
}
func visible(s objectstore.Snapshot, p []string) objectstore.Snapshot {
	out := objectstore.Snapshot{}
	for k, v := range s {
		if Selected(k, p) {
			out[k] = v
		}
	}
	return out
}
func (w *Workspace) Ready() error {
	if _, e := os.Stat(filepath.Join(w.Root, ".crease", "journal.json")); e == nil {
		return errors.New("interrupted workspace update; run crease recover before continuing")
	}
	return nil
}
func (w *Workspace) Tracked() ([]string, error) {
	if e := w.loadIndex(); e != nil {
		return nil, e
	}
	var generation int64
	if e := w.DB.QueryRow(`SELECT generation FROM workspace_revision WHERE id=1`).Scan(&generation); e != nil {
		return nil, e
	}
	if w.trackedCache != nil && generation == w.indexGeneration {
		return w.trackedCache, nil
	}
	rows, e := w.DB.Query(`SELECT path FROM tracked ORDER BY path`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var p string
		if e = rows.Scan(&p); e != nil {
			return nil, e
		}
		out = append(out, p)
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	w.trackedCache = out
	w.indexGeneration = generation
	w.monitorEpoch = ""
	w.indexDirty = true
	return out, nil
}

// SafePath refuses symlinks in every existing component, including the leaf.
func (w *Workspace) SafePath(p string) (string, error) {
	if !model.ValidPath(p) {
		return "", fmt.Errorf("unsafe path %q", p)
	}
	parts := strings.Split(p, "/")
	cur := w.Root
	for _, part := range parts {
		cur = filepath.Join(cur, part)
		st, e := os.Lstat(cur)
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return "", e
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("symlinks are unsupported: %s", p)
		}
	}
	return filepath.Join(w.Root, filepath.FromSlash(p)), nil
}
func (w *Workspace) ReadFile(p string) (objectstore.File, error) {
	s, e := w.newScan()
	if e != nil {
		return objectstore.File{}, e
	}
	defer s.close()
	f, e := s.read(p, true)
	if e == nil {
		e = s.check()
	}
	return f, e
}
func (w *Workspace) ignored(p string, isDir bool, patterns []string) bool {
	if !model.ValidPath(p) {
		return true
	}
	for _, line := range patterns {
		pat := strings.TrimSpace(line)
		if pat == "" || strings.HasPrefix(pat, "#") {
			continue
		}
		dirOnly := strings.HasSuffix(pat, "/")
		pat = strings.Trim(pat, "/")
		if p == pat || strings.HasPrefix(p, pat+"/") {
			if !dirOnly || isDir || p != pat {
				return true
			}
		}
		if !dirOnly || isDir {
			if ok, _ := path.Match(pat, p); ok {
				return true
			}
			if !strings.Contains(pat, "/") {
				for _, part := range strings.Split(p, "/") {
					if ok, _ := path.Match(pat, part); ok {
						return true
					}
				}
			}
		}
	}
	return false
}
func (w *Workspace) ignorePatterns() []string {
	b, _ := os.ReadFile(filepath.Join(w.Root, ".creaseignore"))
	if len(b) == 0 {
		return nil
	}
	raw := strings.Split(string(b), "\n")
	out := raw[:0]
	for _, line := range raw {
		pat := strings.TrimSpace(line)
		if pat == "" || strings.HasPrefix(pat, "#") {
			continue
		}
		out = append(out, pat)
	}
	return out
}
func (w *Workspace) discover(start string) ([]string, error) {
	return w.discoverWith(start, w.Sparse(), w.ignorePatterns())
}
func (w *Workspace) discoverWith(start string, prefix, patterns []string) ([]string, error) {
	if start != w.Root && len(patterns) > 0 {
		rel, e := filepath.Rel(w.Root, start)
		if e != nil {
			return nil, e
		}
		p := filepath.ToSlash(rel)
		if p != "." {
			for i := 0; i < len(p); i++ {
				if p[i] == '/' && w.ignored(p[:i], true, patterns) {
					return nil, nil
				}
			}
		}
	}
	var out []string
	e := filepath.WalkDir(start, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, e := filepath.Rel(w.Root, file)
		if e != nil {
			return e
		}
		p := filepath.ToSlash(rel)
		if p == "." {
			return nil
		}
		if w.ignored(p, d.IsDir(), patterns) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are unsupported: %s", p)
		}
		if !d.IsDir() && Selected(p, prefix) {
			out = append(out, p)
		}
		return nil
	})
	if e == nil && len(out) > 1 {
		sort.Strings(out)
	}
	return out, e
}
func (w *Workspace) Add(args []string, cwd string) error {
	if e := w.Ready(); e != nil {
		return e
	}
	var all []string
	for _, arg := range args {
		file := arg
		if !filepath.IsAbs(file) {
			file = filepath.Join(cwd, arg)
		}
		file = filepath.Clean(file)
		rel, e := filepath.Rel(w.Root, file)
		if e != nil {
			return e
		}
		if rel != "." {
			if _, e = w.SafePath(filepath.ToSlash(rel)); e != nil {
				return e
			}
		}
		files, e := w.discover(file)
		if e != nil {
			return e
		}
		all = append(all, files...)
	}
	tx, e := w.DB.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	for _, p := range all {
		if _, e = tx.Exec(`INSERT OR IGNORE INTO tracked VALUES (?)`, p); e != nil {
			return e
		}
	}
	return tx.Commit()
}
func (w *Workspace) baseSnapshot(head string) (objectstore.Snapshot, error) {
	if e := w.loadIndex(); e != nil {
		return nil, e
	}
	if w.base == nil || w.baseID != head {
		base, e := w.Store.Snapshot(head)
		if e != nil {
			return nil, e
		}
		w.baseID = head
		w.base = base
		w.indexDirty = true
	}
	return w.base, nil
}
func (w *Workspace) CommittedSnapshot(head string) (objectstore.Snapshot, error) {
	current, e := w.Head()
	if e != nil {
		return nil, e
	}
	if current == head {
		return w.baseSnapshot(head)
	}
	return w.Store.Snapshot(head)
}
func (w *Workspace) Snapshot() (objectstore.Snapshot, error)        { return w.workingSnapshot(true) }
func (w *Workspace) InspectSnapshot() (objectstore.Snapshot, error) { return w.workingSnapshot(false) }
func (w *Workspace) workingBase(head string) (objectstore.Snapshot, error) {
	pending, e := w.MergeState()
	if e != nil {
		return nil, e
	}
	if pending != nil {
		if pending.Branch != w.Branch() {
			return nil, errors.New("pending merge belongs to a different branch")
		}
		if pending.Head == head {
			return w.Store.Snapshot(pending.Pending)
		}
		if head == "" {
			return nil, errors.New("branch changed during pending merge")
		}
		c, e := w.Store.Commit(head)
		if e != nil {
			return nil, e
		}
		if len(c.Parents) != 2 || c.Parents[0] != pending.Head || c.Parents[1] != pending.Other {
			return nil, errors.New("branch changed during pending merge")
		}
	}
	return w.baseSnapshot(head)
}
func (w *Workspace) workingSnapshot(persist bool) (objectstore.Snapshot, error) {
	head, e := w.Head()
	if e != nil {
		return nil, e
	}
	if _, e = w.baseSnapshot(head); e != nil {
		return nil, e
	}
	base, e := w.workingBase(head)
	if e != nil {
		return nil, e
	}
	tracked, e := w.Tracked()
	if e != nil {
		return nil, e
	}
	return w.snapshotFrom(base, tracked, persist)
}
func (w *Workspace) snapshotFrom(base objectstore.Snapshot, tracked []string, persist bool) (objectstore.Snapshot, error) {
	scan, e := w.newScan()
	if e != nil {
		return nil, e
	}
	defer scan.close()
	out := maps.Clone(base)
	known := make(map[string]bool, len(tracked))
	prefixes := w.Sparse()
	for _, p := range tracked {
		known[p] = true
	}
	for p := range out {
		if Selected(p, prefixes) && !known[p] {
			delete(out, p)
		}
	}
	events := w.monitorChanges()
	dirty := eventSet(events)
	for _, p := range tracked {
		if !Selected(p, prefixes) {
			continue
		}
		if events != nil && !events.Full && !candidate(p, dirty) {
			if c, ok := w.cache[p]; ok {
				if c.deleted {
					delete(out, p)
					continue
				}
				file := objectstore.File{ID: c.id, Mode: c.mode}
				if !persist || file == base[p] || w.Store.Exists(c.id) {
					out[p] = file
					continue
				}
			}
		}
		f, e := scan.read(p, persist)
		if os.IsNotExist(e) {
			delete(out, p)
			if c := w.cache[p]; !c.deleted {
				c.deleted = true
				w.cache[p] = c
				w.indexDirty = true
			}
			continue
		}
		if e != nil {
			return nil, e
		}
		out[p] = f
	}
	if e = scan.check(); e != nil {
		return nil, e
	}
	if events != nil {
		if e = w.updateDiscovery(events); e != nil {
			w.monitorEpoch = ""
			w.discoveryReady = false
			return nil, e
		}
	}

	return out, nil
}
func (w *Workspace) Status() ([]Change, error) {
	if e := w.Ready(); e != nil {
		return nil, e
	}
	head, e := w.Head()
	if e != nil {
		return nil, e
	}
	base, e := w.baseSnapshot(head)
	if e != nil {
		return nil, e
	}
	workBase, e := w.workingBase(head)
	if e != nil {
		return nil, e
	}
	tracked, e := w.Tracked()
	if e != nil {
		return nil, e
	}
	current, e := w.snapshotFrom(workBase, tracked, false)
	if e != nil {
		return nil, e
	}
	var out []Change
	prefixes := w.Sparse()
	for p, f := range current {
		if !Selected(p, prefixes) {
			continue
		}
		if b, ok := base[p]; !ok {
			out = append(out, Change{"A", p})
		} else if b != f {
			out = append(out, Change{"M", p})
		}
	}
	for p := range base {
		if _, ok := current[p]; !ok && Selected(p, prefixes) {
			out = append(out, Change{"D", p})
		}
	}
	known := map[string]bool{}
	for _, p := range tracked {
		known[p] = true
	}
	files := w.discovered
	if !w.discoveryReady {
		files, e = w.discover(w.Root)
		if e != nil {
			return nil, e
		}
	}
	for _, p := range files {
		if !known[p] {
			out = append(out, Change{"?", p})
		}
	}
	// Untracking a file can emit both D and ? for a path. Keep D first.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path == out[j].Path {
			return out[i].Code != "?" && out[j].Code == "?"
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}
func (w *Workspace) Clean() error {
	changes, e := w.Status()
	if e != nil {
		return e
	}
	for _, c := range changes {
		if c.Code != "?" {
			return errors.New("workspace has tracked changes; commit or explicitly restore them first")
		}
	}
	return nil
}
func (w *Workspace) Commit(message, author string, parents []string) (string, error) {
	return w.commit(message, author, parents, nil, CommitGuard{})
}

// CommitPaths commits only selected tracked changes. Nil paths selects all
// tracked changes, including the resolution of a pending merge.
func (w *Workspace) CommitPaths(message, author string, paths []string, guard CommitGuard) (string, error) {
	return w.commit(message, author, nil, paths, guard)
}

func (w *Workspace) commit(message, author string, parents, paths []string, guard CommitGuard) (string, error) {
	if e := w.Ready(); e != nil {
		return "", e
	}
	if strings.TrimSpace(message) == "" {
		return "", errors.New("commit message is required")
	}
	head, e := w.Head()
	if e != nil {
		return "", e
	}
	pending, e := w.MergeState()
	if e != nil {
		return "", e
	}
	if pending != nil {
		if paths != nil {
			return "", errors.New("cannot commit selected paths during a pending merge")
		}
		if pending.Branch != w.Branch() {
			return "", errors.New("pending merge belongs to a different branch")
		}
		if pending.Head != head {
			if head == "" {
				return "", errors.New("branch changed during pending merge")
			}
			c, e := w.Store.Commit(head)
			if e != nil {
				return "", e
			}
			if len(c.Parents) == 2 && c.Parents[0] == pending.Head && c.Parents[1] == pending.Other {
				if e = w.restoreSparse(pending.Branch, head, pending.Sparse); e != nil {
					return "", e
				}
				if e = w.ClearMerge(); e != nil {
					return "", e
				}
				pending = nil
			} else {
				return "", errors.New("branch changed during pending merge")
			}
		} else {
			parents = []string{head, pending.Other}
		}
	}
	var snapshot objectstore.Snapshot
	var removed []string
	if guard.Hunks != nil {
		_, snapshot, _, e = w.hunkSnapshot(head, paths, guard.Hunks, true)
	} else if paths == nil {
		snapshot, e = w.Snapshot()
	} else {
		snapshot, removed, e = w.scopedSnapshot(head, paths, true)
	}
	if e != nil {
		return "", e
	}
	treeBase := head
	var base objectstore.Snapshot
	if pending != nil {
		treeBase = pending.Pending
		base, e = w.Store.Snapshot(pending.Pending)
	} else {
		base, e = w.baseSnapshot(head)
	}
	if e != nil {
		return "", e
	}
	changes := objectstore.FileChanges(base, snapshot)
	if paths != nil && len(changes) == 0 {
		return "", errors.New("nothing to commit in selected paths")
	}
	root := ""
	if treeBase != "" {
		cm, err := w.Store.Commit(treeBase)
		if err != nil {
			return "", err
		}
		root = cm.Tree
	}
	tree, e := w.Store.UpdateTree(root, changes)
	if e != nil {
		return "", e
	}
	if parents == nil {
		parents = []string{}
		if head != "" {
			parents = append(parents, head)
		}
	}
	branch := w.Branch()
	if err := guard.Check(branch, parents, tree); err != nil {
		return "", err
	}
	if head != "" && len(parents) < 2 {
		old, e := w.Store.Commit(head)
		if e != nil {
			return "", e
		}
		if old.Tree == tree {
			return "", errors.New("nothing to commit")
		}
	}
	id, e := w.Store.PutJSON("commit", model.Commit{Tree: tree, Parents: parents, Author: author, Time: time.Now().UTC().Format(time.RFC3339Nano), Message: message})
	if e != nil {
		return "", e
	}
	if e = w.Store.Flush(); e != nil {
		return "", e
	}
	tx, e := w.DB.Begin()
	if e != nil {
		return "", e
	}
	defer tx.Rollback()
	result, e := tx.Exec(`UPDATE branches SET head=? WHERE name=? AND head=?`, id, branch, head)
	if e != nil {
		return "", e
	}
	if n, err := result.RowsAffected(); err != nil {
		return "", err
	} else if n != 1 {
		return "", errors.New("branch changed during commit")
	}
	if _, e = tx.Exec(`INSERT INTO movements(branch,old,head,time) VALUES (?,?,?,?)`, branch, head, id, time.Now().UTC().Format(time.RFC3339Nano)); e != nil {
		return "", e
	}
	if paths == nil {
		if e = replaceTracked(tx, snapshot); e != nil {
			return "", e
		}
	} else {
		// Scoped commits never change tracking outside the selection. All
		// additions are already tracked, so only deletions need a write.
		for _, p := range removed {
			if _, e = tx.Exec(`DELETE FROM tracked WHERE path=?`, p); e != nil {
				return "", e
			}
		}
	}
	if e = tx.Commit(); e != nil {
		return "", e
	}
	w.baseID = id
	w.base = snapshot
	w.indexDirty = true
	if pending != nil {
		if e = w.restoreSparse(branch, id, pending.Sparse); e != nil {
			return id, e
		}
		if e = w.ClearMerge(); e != nil {
			return id, e
		}
	}
	return id, nil
}
func (w *Workspace) restoreSparse(branch, head string, sparse []string) error {
	if slices.Equal(w.Sparse(), sparse) {
		return nil
	}
	return w.Checkout(branch, head, false, false, sparse)
}
func replaceTracked(tx *sql.Tx, s objectstore.Snapshot) error {
	rows, e := tx.Query(`SELECT path FROM tracked`)
	if e != nil {
		return e
	}
	old := map[string]bool{}
	for rows.Next() {
		var p string
		if e = rows.Scan(&p); e != nil {
			rows.Close()
			return e
		}
		old[p] = true
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	var insert, remove *sql.Stmt
	defer func() {
		if insert != nil {
			insert.Close()
		}
		if remove != nil {
			remove.Close()
		}
	}()
	for p := range s {
		if old[p] {
			continue
		}
		if insert == nil {
			insert, e = tx.Prepare(`INSERT INTO tracked VALUES (?)`)
			if e != nil {
				return e
			}
		}
		if _, e = insert.Exec(p); e != nil {
			return e
		}
	}
	for p := range old {
		if _, ok := s[p]; ok {
			continue
		}
		if remove == nil {
			remove, e = tx.Prepare(`DELETE FROM tracked WHERE path=?`)
			if e != nil {
				return e
			}
		}
		if _, e = remove.Exec(p); e != nil {
			return e
		}
	}
	return nil
}
func (w *Workspace) CreateBranch(name string) error {
	if e := w.Ready(); e != nil {
		return e
	}
	if !model.ValidRef(name) {
		return errors.New("invalid branch name")
	}
	head, e := w.Head()
	if e != nil {
		return e
	}
	_, e = w.DB.Exec(`INSERT INTO branches VALUES (?,?)`, name, head)
	return e
}
func (w *Workspace) Switch(name string) error {
	head, e := objectstore.Ref(w.DB, name)
	if e != nil {
		return e
	}
	return w.Checkout(name, head, true, false, w.Sparse())
}

func (w *Workspace) StartMerge(m MergeState, sparse []string) error {
	return w.checkout(m.Branch, m.Pending, false, false, sparse, checkoutOptions{merge: &m})
}

func (w *Workspace) Checkout(branch, head string, move, force bool, sparse []string) error {
	return w.checkout(branch, head, move, force, sparse, checkoutOptions{})
}

type checkoutOptions struct {
	merge      *MergeState
	checkpoint int64
	landing    bool
}

func (w *Workspace) checkout(branch, head string, move, force bool, sparse []string, opts checkoutOptions) error {
	merge := opts.merge
	if e := w.Ready(); e != nil {
		return e
	}
	if !model.ValidRef(branch) || (head != "" && !model.ValidID(head)) {
		return errors.New("invalid checkout reference")
	}
	for _, p := range sparse {
		if !model.ValidPath(p) {
			return errors.New("invalid checkout selection")
		}
	}
	if merge != nil {
		if move || merge.Branch != branch || merge.Pending != head {
			return errors.New("invalid pending merge")
		}
		if old, e := w.MergeState(); e != nil {
			return e
		} else if old != nil {
			return errors.New("a merge is already pending")
		}
		if e := w.validateMergeState(*merge); e != nil {
			return e
		}
		if merge.Branch != w.Branch() {
			return errors.New("pending merge belongs to a different branch")
		}
		if curHead, e := w.Head(); e != nil {
			return e
		} else if merge.Head != curHead {
			return errors.New("branch changed during pending merge")
		}
	}
	if !force {
		if e := w.Clean(); e != nil {
			return e
		}
	}
	from, e := w.Snapshot()
	if e != nil {
		return e
	}
	full, e := w.Store.Snapshot(head)
	if e != nil {
		return e
	}
	j := Journal{From: visible(from, w.Sparse()), To: visible(full, sparse), Full: full, Branch: branch, Head: head, Move: move, Sparse: sparse, Merge: merge, Checkpoint: opts.checkpoint, Landing: opts.landing}
	if j.Checkpoint != 0 {
		tracked, err := w.checkpointPaths(j)
		if err != nil {
			return err
		}
		// A path added since save may have held private, untracked work at
		// that point. Restore its tracking state without deleting its bytes.
		// Exclude it before checking for collisions and persisting the journal.
		for p := range j.From {
			if _, ok := tracked[p]; !ok {
				delete(j.From, p)
			}
		}
	}
	if e = w.checkCheckoutPaths(j); e != nil {
		return e
	}
	for _, f := range j.To {
		o, e := w.Store.Get(f.ID)
		if e != nil {
			return e
		}
		if o.Type != "blob" {
			return errors.New("expected blob")
		}
	}
	if e = w.Store.Flush(); e != nil {
		return e
	}
	b, e := json.Marshal(j)
	if e != nil {
		return e
	}
	if e = objectstore.Atomic(filepath.Join(w.Root, ".crease", "journal.json"), b, 0600); e != nil {
		return e
	}
	if w.afterJournal != nil {
		if e = w.afterJournal(); e != nil {
			return e
		}
	}
	return w.apply(j, false)
}

// PreviewCheckout checks the same filesystem obstacles as a real checkout.
// Its target may include synthesized blobs that only exist as preview IDs.
func (w *Workspace) PreviewCheckout(from, target objectstore.Snapshot, sparse []string) error {
	return w.checkCheckoutPaths(Journal{
		From: visible(from, w.Sparse()), To: visible(target, sparse), Full: target,
	})
}

func (w *Workspace) checkCheckoutPaths(j Journal) error {
	if e := checkSnapshotCollisions(j.From); e != nil {
		return e
	}
	if e := checkSnapshotCollisions(j.To); e != nil {
		return e
	}
	if e := checkSnapshotCollisions(j.Full); e != nil {
		return e
	}
	removedFiles := removedSet(j.From, j.To)
	for p := range j.From {
		if e := w.checkFromPath(p, j.To, false); e != nil {
			return e
		}
	}
	for p, f := range j.To {
		if !model.ValidPath(p) || !model.ValidID(f.ID) || (f.Mode != "file" && f.Mode != "exec") {
			return errors.New("invalid checkout entry")
		}
		if e := w.checkTargetPath(p, j.From, removedFiles, false); e != nil {
			return e
		}
	}
	return nil
}

func (w *Workspace) Recover() error {
	b, e := os.ReadFile(filepath.Join(w.Root, ".crease", "journal.json"))
	if e != nil {
		return e
	}
	var j Journal
	if e = json.Unmarshal(b, &j); e != nil {
		return e
	}
	return w.apply(j, true)
}
func (w *Workspace) apply(j Journal, recovering bool) error {
	// Validate everything before a journal can remove or overwrite a path.
	if _, err := w.landingTasks(j); err != nil {
		return err
	}
	if !model.ValidRef(j.Branch) || (j.Head != "" && !model.ValidID(j.Head)) {
		return errors.New("invalid operation journal reference")
	}
	for _, p := range j.Sparse {
		if !model.ValidPath(p) {
			return errors.New("invalid operation journal selection")
		}
	}
	if j.Merge != nil {
		if e := w.validateMergeState(*j.Merge); e != nil {
			return e
		}
		if j.Move || j.Merge.Branch != j.Branch || j.Merge.Pending != j.Head {
			return errors.New("invalid operation journal merge state")
		}
		if j.Merge.Branch != w.Branch() {
			return errors.New("pending merge belongs to a different branch")
		}
		if head, e := w.Head(); e != nil {
			return e
		} else if head != j.Merge.Head {
			return errors.New("branch changed during pending merge")
		}
	}
	full, e := w.Store.Snapshot(j.Head)
	if e != nil {
		return e
	}
	if !maps.Equal(full, j.Full) || !maps.Equal(visible(full, j.Sparse), j.To) {
		return errors.New("operation journal does not match its commit")
	}
	tracked := j.Full
	if j.Checkpoint != 0 {
		tracked, e = w.checkpointPaths(j)
		if e != nil {
			return e
		}
	}
	for _, s := range []objectstore.Snapshot{j.From, j.To, j.Full} {
		if e := checkSnapshotCollisions(s); e != nil {
			return e
		}
		for p, f := range s {
			if !model.ValidPath(p) || !model.ValidID(f.ID) || (f.Mode != "file" && f.Mode != "exec") {
				return errors.New("invalid operation journal")
			}
		}
	}
	removedFiles := removedSet(j.From, j.To)
	targetDirs := snapshotDirs(j.To)
	removedDirs := mapDirs(removedFiles)
	for p := range j.From {
		if e := w.checkFromPath(p, j.To, recovering); e != nil {
			return e
		}
	}
	for p, f := range j.To {
		if e := w.checkTargetPath(p, j.From, removedFiles, recovering); e != nil {
			return e
		}
		o, e := w.Store.Get(f.ID)
		if e != nil {
			return e
		}
		if o.Type != "blob" {
			return errors.New("expected blob")
		}
	}
	if recovering {
		for _, p := range slices.Sorted(maps.Keys(union(j.From, j.To))) {
			st, anc, e := w.inspectPath(p)
			if os.IsNotExist(e) {
				continue
			}
			if e != nil {
				return e
			}
			if anc != "" {
				if !st.Mode().IsRegular() {
					return fmt.Errorf("symlinks and special files are unsupported: %s", anc)
				}
				_, inFrom := j.From[anc]
				_, inTo := j.To[anc]
				if inFrom || inTo {
					continue
				}
				return fmt.Errorf("path changed after interruption; save it elsewhere before recovering: %s", anc)
			}
			if st.IsDir() {
				if removedFiles[p] && targetDirs[p] {
					continue
				}
				if _, inTo := j.To[p]; inTo && removedDirs[p] {
					continue
				}
				return fmt.Errorf("path changed after interruption; save it elsewhere before recovering: %s", p)
			}
			if !st.Mode().IsRegular() {
				return fmt.Errorf("symlinks and special files are unsupported: %s", p)
			}
			f, e := w.ReadFile(p)
			if os.IsNotExist(e) {
				continue
			}
			if e != nil {
				return e
			}
			if !matchesJournalFile(f, j.From[p]) && !matchesJournalFile(f, j.To[p]) {
				return fmt.Errorf("path changed after interruption; save it elsewhere before recovering: %s", p)
			}
		}
	}
	var removed []string
	for p := range removedFiles {
		removed = append(removed, p)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(removed)))
	for _, p := range removed {
		st, anc, e := w.inspectPath(p)
		if e != nil && !os.IsNotExist(e) {
			return e
		}
		if anc != "" {
			// An ancestor has already been replaced by a target regular file during recovery.
			continue
		}
		file := filepath.Join(w.Root, filepath.FromSlash(p))
		if e == nil {
			if st.IsDir() && recovering && targetDirs[p] {
				// p has already transitioned from a file to a target directory during recovery.
				continue
			}
			if e = os.Remove(file); e != nil && !os.IsNotExist(e) {
				return e
			}
		}
		for dir := filepath.Dir(file); dir != w.Root; dir = filepath.Dir(dir) {
			if e := os.Remove(dir); e != nil && !os.IsNotExist(e) {
				break
			}
		}
	}
	if w.afterRemove != nil {
		if e = w.afterRemove(); e != nil {
			return e
		}
	}
	toPaths := slices.Sorted(maps.Keys(j.To))
	for _, p := range toPaths {
		f := j.To[p]
		if old, ok := j.From[p]; ok && old == f && !recovering {
			continue
		}
		file, e := w.SafePath(p)
		if e != nil {
			return e
		}
		o, e := w.Store.Get(f.ID)
		if e != nil {
			return e
		}
		if o.Type != "blob" {
			return errors.New("expected blob")
		}
		mode := os.FileMode(0644)
		if f.Mode == "exec" {
			mode = 0755
		}
		if e = objectstore.Atomic(file, o.Data, mode); e != nil {
			return e
		}
		if w.afterWrite != nil {
			if e = w.afterWrite(p); e != nil {
				return e
			}
		}
	}
	return w.publishCheckout(j, tracked)
}

// A Windows scan infers executable mode from the previous checkout. During
// an interrupted clone there may be no previous checkout to infer it from.
// The blob must still match exactly. Publication retains the journal's mode.
func matchesJournalFile(actual, recorded objectstore.File) bool {
	return actual.ID == recorded.ID && (runtime.GOOS == "windows" || actual.Mode == recorded.Mode)
}

func (w *Workspace) finishCheckout(j Journal) error {
	return w.publishCheckout(j, j.Full)
}

// publishCheckout commits metadata only after working files are durable. A
// checkpoint may track missing paths in addition to the files in its tree.
func (w *Workspace) publishCheckout(j Journal, tracked objectstore.Snapshot) error {
	tasks, err := w.landingTasks(j)
	if err != nil {
		return err
	}
	if j.Merge != nil {
		mb, e := json.Marshal(*j.Merge)
		if e != nil {
			return e
		}
		if e = objectstore.Atomic(filepath.Join(w.Root, ".crease", "merge.json"), mb, 0600); e != nil {
			return e
		}
	}
	tx, e := w.DB.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	if e = replaceTracked(tx, tracked); e != nil {
		return e
	}
	for _, task := range tasks {
		if task.State == "landed" {
			continue
		}
		task.State, task.Landed = "landed", j.Head
		if e = saveTask(tx, &task); e != nil {
			return e
		}
	}
	if j.Move {
		var old string
		_ = tx.QueryRow(`SELECT head FROM branches WHERE name=?`, j.Branch).Scan(&old)
		if _, e = tx.Exec(`INSERT INTO branches VALUES (?,?) ON CONFLICT(name) DO UPDATE SET head=excluded.head`, j.Branch, j.Head); e != nil {
			return e
		}
		if _, e = tx.Exec(`INSERT INTO config VALUES ('branch',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, j.Branch); e != nil {
			return e
		}
		if !j.Landing || old != j.Head {
			if _, e = tx.Exec(`INSERT INTO movements(branch,old,head,time) VALUES (?,?,?,?)`, j.Branch, old, j.Head, time.Now().UTC().Format(time.RFC3339Nano)); e != nil {
				return e
			}
		}
	}
	sparse := j.Sparse
	if sparse == nil {
		sparse = []string{}
	}
	b, _ := json.Marshal(sparse)
	if _, e = tx.Exec(`UPDATE config SET value=? WHERE key='sparse'`, string(b)); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	if w.beforeRemoveJournal != nil {
		if e = w.beforeRemoveJournal(); e != nil {
			return e
		}
	}
	if e = os.Remove(filepath.Join(w.Root, ".crease", "journal.json")); e != nil {
		return e
	}
	if e = objectstore.SyncDir(filepath.Join(w.Root, ".crease")); e != nil {
		return e
	}
	if j.Merge == nil {
		if pending, err := w.MergeState(); err == nil && pending != nil && pending.Branch == w.Branch() {
			if head, err := w.Head(); err == nil && head != "" && head != pending.Head {
				if c, err := w.Store.Commit(head); err == nil && len(c.Parents) == 2 && c.Parents[0] == pending.Head && c.Parents[1] == pending.Other && slices.Equal(w.Sparse(), pending.Sparse) {
					if err = w.ClearMerge(); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}
func union(a, b objectstore.Snapshot) map[string]bool {
	out := map[string]bool{}
	for p := range a {
		out[p] = true
	}
	for p := range b {
		out[p] = true
	}
	return out
}

func removedSet(from, to objectstore.Snapshot) map[string]bool {
	out := map[string]bool{}
	for p := range from {
		if _, ok := to[p]; !ok {
			out[p] = true
		}
	}
	return out
}

func snapshotDirs(s objectstore.Snapshot) map[string]bool {
	out := map[string]bool{}
	for p := range s {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			out[d] = true
		}
	}
	return out
}

func mapDirs(paths map[string]bool) map[string]bool {
	out := map[string]bool{}
	for p := range paths {
		for d := path.Dir(p); d != "."; d = path.Dir(d) {
			out[d] = true
		}
	}
	return out
}

func checkSnapshotCollisions(s objectstore.Snapshot) error {
	dirs := snapshotDirs(s)
	for p := range s {
		if dirs[p] {
			return errors.New("file/directory collision")
		}
	}
	return nil
}

// inspectPath walks components of p from w.Root without following symlinks.
// If p or any parent does not exist, err is os.ErrNotExist.
// If a strict ancestor exists as a non-directory, blockedAncestor names that
// ancestor and st is its Lstat metadata. Symlinks always return an error.
func (w *Workspace) inspectPath(p string) (os.FileInfo, string, error) {
	if !model.ValidPath(p) {
		return nil, "", fmt.Errorf("unsafe path %q", p)
	}
	parts := strings.Split(p, "/")
	cur := w.Root
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		st, e := os.Lstat(cur)
		if os.IsNotExist(e) {
			return nil, "", os.ErrNotExist
		}
		if e != nil {
			return nil, "", e
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return nil, "", fmt.Errorf("symlinks are unsupported: %s", p)
		}
		if i < len(parts)-1 && !st.IsDir() {
			return st, strings.Join(parts[:i+1], "/"), nil
		}
		if i == len(parts)-1 {
			return st, "", nil
		}
	}
	return nil, "", os.ErrNotExist
}

func (w *Workspace) checkFromPath(p string, jTo objectstore.Snapshot, recovering bool) error {
	st, anc, e := w.inspectPath(p)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	if anc != "" {
		if !st.Mode().IsRegular() {
			return fmt.Errorf("symlinks and special files are unsupported: %s", anc)
		}
		if recovering {
			if _, ok := jTo[anc]; ok {
				return nil
			}
		}
		return fmt.Errorf("path changed after interruption; save it elsewhere before recovering: %s", anc)
	}
	return nil
}

// verifyRemovableDir checks that every entry under dirRel on disk is either a
// tracked regular file scheduled for removal or an ancestor directory of one.
// It never follows symlinks, never applies .creaseignore, and never deletes anything.
func (w *Workspace) verifyRemovableDir(dirRel string, removedFiles map[string]bool) error {
	allowedFiles := map[string]bool{}
	prefix := dirRel + "/"
	for p := range removedFiles {
		if strings.HasPrefix(p, prefix) {
			allowedFiles[p] = true
		}
	}
	if len(allowedFiles) == 0 {
		return fmt.Errorf("untracked path would be overwritten: %s", dirRel)
	}
	allowedDirs := map[string]bool{dirRel: true}
	for p := range allowedFiles {
		for d := path.Dir(p); d != "." && d != dirRel; d = path.Dir(d) {
			allowedDirs[d] = true
		}
	}
	var walk func(rel string) error
	walk = func(rel string) error {
		entries, e := os.ReadDir(filepath.Join(w.Root, filepath.FromSlash(rel)))
		if e != nil {
			return e
		}
		for _, entry := range entries {
			child := rel + "/" + entry.Name()
			st, e := os.Lstat(filepath.Join(w.Root, filepath.FromSlash(child)))
			if e != nil {
				return e
			}
			if st.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("symlinks are unsupported: %s", child)
			}
			if st.IsDir() {
				if !allowedDirs[child] {
					return fmt.Errorf("untracked path would be overwritten: %s", child)
				}
				if e := walk(child); e != nil {
					return e
				}
				continue
			}
			if !st.Mode().IsRegular() {
				return fmt.Errorf("symlinks and special files are unsupported: %s", child)
			}
			if !allowedFiles[child] {
				return fmt.Errorf("untracked path would be overwritten: %s", child)
			}
		}
		return nil
	}
	return walk(dirRel)
}

func (w *Workspace) checkTargetPath(p string, jFrom objectstore.Snapshot, removedFiles map[string]bool, recovering bool) error {
	st, anc, e := w.inspectPath(p)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	if anc != "" {
		if !st.Mode().IsRegular() {
			return fmt.Errorf("symlinks and special files are unsupported: %s", anc)
		}
		if !removedFiles[anc] {
			return fmt.Errorf("untracked path would be overwritten: %s", anc)
		}
		return nil
	}
	if st.IsDir() {
		return w.verifyRemovableDir(p, removedFiles)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("symlinks and special files are unsupported: %s", p)
	}
	if !recovering {
		if _, ok := jFrom[p]; !ok {
			return fmt.Errorf("untracked path would be overwritten: %s", p)
		}
	}
	return nil
}

func (w *Workspace) SetSparse(paths []string) error {
	for _, p := range paths {
		if !model.ValidPath(p) {
			return fmt.Errorf("invalid sparse path %q", p)
		}
	}
	head, e := w.Head()
	if e != nil {
		return e
	}
	return w.Checkout(w.Branch(), head, true, false, paths)
}
func (w *Workspace) Untrack(p string) error {
	if !model.ValidPath(p) {
		return errors.New("invalid path")
	}
	// In UTF-8/BINARY collation, '/' (0x2f) is immediately followed by '0' (0x30),
	// so path>=p+"/" AND path<p+"0" matches exactly descendants of p without
	// SQLite LIKE wildcards or substr byte/character length mismatches.
	_, e := w.DB.Exec(`DELETE FROM tracked WHERE path=? OR (path>=? AND path<?)`, p, p+"/", p+"0")
	return e
}
