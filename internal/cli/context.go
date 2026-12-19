package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"crease/internal/workspace"
)

const contextUsage = "context [--json] [--limit N] [--since REF] [-- PATH...]"

func init() {
	registerLocal("context", contextUsage+"\n\nSummarize local changes, claims, checkpoints and recent first-parent history.\n--limit sets rows per section (default 8, max 50). --since excludes the named revision and older history.", "Summarize local work for a handoff", (*app).workspaceContext)
}

type contextReport struct {
	Branch        string              `json:"branch"`
	Head          string              `json:"head"`
	Scope         []string            `json:"scope"`
	Sparse        []string            `json:"sparse"`
	Changes       []statusChange      `json:"changes"`
	ChangeCount   int                 `json:"changeCount"`
	Untracked     int                 `json:"untracked"`
	Merge         *statusMerge        `json:"merge"`
	ConflictCount int                 `json:"conflictCount"`
	Tasks         []contextTask       `json:"tasks"`
	Checkpoints   []contextCheckpoint `json:"checkpoints"`
	History       contextHistory      `json:"history"`
	Blockers      []string            `json:"blockers"`
	Next          []string            `json:"next"`
	Truncated     []string            `json:"truncated"`
}

type contextTask struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Owner string `json:"owner"`
	Claim string `json:"claim"`
	Title string `json:"title"`
}

type contextCheckpoint struct {
	ID      int64  `json:"id"`
	Branch  string `json:"branch"`
	Head    string `json:"head"`
	Time    string `json:"time"`
	Subject string `json:"subject"`
}

// Copy only the subject so a short report doesn't retain entire commit bodies.
func contextSubject(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 160 {
		n := 160
		for !utf8.RuneStart(s[n]) {
			n--
		}
		return s[:n] + "…"
	}
	return strings.Clone(s)
}

func (a *app) workspaceContext(w *workspace.Workspace, args []string) error {
	f := a.flags("context")
	asJSON := f.Bool("json", false, "emit structured context")
	limit := f.Int("limit", 8, "rows per section")
	var since string
	f.Func("since", "exclusive first-parent boundary", func(s string) error {
		if s == "" {
			return errors.New("expected revision")
		}
		since = s
		return nil
	})
	var paths []string
	if err := parsePaths(f, args, &paths); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("usage: crease " + contextUsage)
	}
	if *limit < 1 || *limit > 50 {
		return errors.New("--limit must be between 1 and 50")
	}
	if len(paths) > 32 {
		return errors.New("context accepts at most 32 paths")
	}
	scope, err := w.ProjectPaths(a.cwd, paths)
	if err != nil {
		return err
	}
	slices.Sort(scope)
	scope = slices.Compact(scope)
	if len(scope) == 0 || slices.Contains(scope, ".") {
		scope = []string{"."}
	}
	head, err := w.Head()
	if err != nil {
		return err
	}
	r := contextReport{
		Branch: w.Branch(), Head: head, Scope: scope, Sparse: []string{},
		Changes: []statusChange{}, Tasks: []contextTask{}, Checkpoints: []contextCheckpoint{},
		Blockers: []string{}, Next: []string{}, Truncated: []string{},
	}
	if err := r.history(w, since, *limit); err != nil {
		return err
	}
	if err := r.pending(w, *limit); err != nil {
		return err
	}
	if err := r.claims(w, *limit); err != nil {
		return err
	}
	if err := r.checkpoints(w, *limit); err != nil {
		return err
	}
	if len(r.Next) == 0 {
		r.Next = append(r.Next, "crease status --json")
	}
	if *asJSON {
		return writeJSON(a.out, r)
	}
	a.printContext(r)
	return nil
}

func (r *contextReport) pending(w *workspace.Workspace, limit int) error {
	sparse := w.Sparse()
	r.Sparse = append(r.Sparse, sparse[:min(limit, len(sparse))]...)
	if len(sparse) > limit {
		r.Truncated = append(r.Truncated, "sparse")
	}
	pending, err := w.MergeState()
	if err != nil {
		return err
	}
	if pending != nil {
		// Even conflicts outside the scope block scoped commits.
		r.ConflictCount = len(pending.Conflicts)
		r.Merge = &statusMerge{Ref: pending.Ref, Other: pending.Other, Conflicts: append([]string{}, pending.Conflicts[:min(limit, r.ConflictCount)]...)}
		if r.ConflictCount > limit {
			r.Truncated = append(r.Truncated, "conflicts")
		}
		r.Blockers = append(r.Blockers, "Finish or abort the pending merge before starting independent work.")
		r.Next = append(r.Next, "crease status --json", "crease help merge")
	}
	changes, err := w.Status()
	if err != nil {
		return err
	}
	for _, c := range changes {
		if r.Scope[0] != "." && !workspace.Selected(c.Path, r.Scope) {
			continue
		}
		r.ChangeCount++
		if c.Code == "?" {
			r.Untracked++
		}
		if len(r.Changes) < limit {
			r.Changes = append(r.Changes, statusChange{Code: c.Code, Path: c.Path})
		}
	}
	if r.ChangeCount > limit {
		r.Truncated = append(r.Truncated, "changes")
	}
	if r.ChangeCount > r.Untracked {
		r.Next = append(r.Next, "crease diff --stat")
	}
	if r.Untracked > 0 {
		r.Next = append(r.Next, "crease help add")
	}
	return nil
}

func (r *contextReport) claims(w *workspace.Workspace, limit int) error {
	tasks, err := w.Tasks()
	if err != nil {
		return err
	}
	for _, t := range tasks {
		if t.Target != r.Branch || (t.State != "active" && t.State != "submitted") {
			continue
		}
		i := slices.IndexFunc(t.Scope, func(p string) bool {
			return slices.ContainsFunc(r.Scope, func(s string) bool { return overlaps(s, p) })
		})
		if i < 0 {
			continue
		}
		if len(r.Tasks) == limit {
			r.Truncated = append(r.Truncated, "tasks")
			break
		}
		r.Tasks = append(r.Tasks, contextTask{t.Name, t.State, contextSubject(t.Owner), t.Scope[i], contextSubject(t.Title)})
	}
	if len(r.Tasks) > 0 {
		r.Blockers = append(r.Blockers, "Coordinate overlapping claims before starting another task in those paths.")
		r.Next = append(r.Next, "crease task list")
	}
	return nil
}

func (r *contextReport) checkpoints(w *workspace.Workspace, limit int) error {
	rows, err := w.DB.Query("SELECT id,info FROM checkpoints ORDER BY id DESC LIMIT ?", limit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if len(r.Checkpoints) == limit {
			r.Truncated = append(r.Truncated, "checkpoints")
			break
		}
		var cp contextCheckpoint
		var info []byte
		if err := rows.Scan(&cp.ID, &info); err != nil {
			return err
		}
		var saved workspace.Checkpoint
		if err := json.Unmarshal(info, &saved); err != nil {
			return err
		}
		cp.Branch, cp.Head, cp.Time, cp.Subject = saved.Branch, saved.Head, saved.Time, contextSubject(saved.Message)
		r.Checkpoints = append(r.Checkpoints, cp)
	}
	return rows.Err()
}

func (a *app) printContext(r contextReport) {
	out := a.out
	head := short(r.Head)
	if head == "" {
		head = "unborn"
	}
	fmt.Fprintf(out, "%s @ %s  scope %q\n", r.Branch, head, r.Scope)
	if len(r.Sparse) > 0 {
		fmt.Fprintf(out, "Sparse %q\n", r.Sparse)
	}
	if r.Merge != nil {
		fmt.Fprintf(out, "Pending merge %q (%d conflicts) %q\n", r.Merge.Ref, r.ConflictCount, r.Merge.Conflicts)
	}
	fmt.Fprintf(out, "Changes in scope: %d (%d untracked)\n", r.ChangeCount, r.Untracked)
	for _, c := range r.Changes {
		fmt.Fprintf(out, "  %s %s\n", c.Code, quotePath(c.Path))
	}
	for _, t := range r.Tasks {
		fmt.Fprintf(out, "Task %s (%s) %q on %q  %q\n", t.Name, t.State, t.Owner, t.Claim, t.Title)
	}
	for _, cp := range r.Checkpoints {
		fmt.Fprintf(out, "Checkpoint %d  %s  %s@%s  %q\n", cp.ID, cp.Time, cp.Branch, short(cp.Head), cp.Subject)
	}
	fmt.Fprintf(out, "Recent commits (%d scanned)\n", r.History.Scanned)
	for _, c := range r.History.Commits {
		fmt.Fprintf(out, "  %s  %q\n", short(c.ID), c.Subject)
	}
	if r.History.Since != "" {
		fmt.Fprintf(out, "Since %s (boundary reached: %t)\n", short(r.History.Since), r.History.Reached)
	}
	if len(r.Truncated) > 0 {
		fmt.Fprintln(out, "Truncated:", strings.Join(r.Truncated, ", "))
	}
	for _, b := range r.Blockers {
		fmt.Fprintln(out, "Blocker:", b)
	}
	for _, cmd := range r.Next {
		fmt.Fprintln(out, "Next:", cmd)
	}
}
