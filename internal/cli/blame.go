package cli

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"crease/internal/diff"
	"crease/internal/model"
	"crease/internal/syncer"
	"crease/internal/transport"
	"crease/internal/workspace"
)

const blameUsage = "blame [--json] [-L START[,END]] [--history [-n LIMIT]] [REF] [--] PATH"

func init() {
	registerLocal("blame", blameUsage+"\n\nTrace committed lines at a repository-relative path. -L is one-based and inclusive. --history follows replacements along the first parent.", "Trace source lines to their commits", (*app).blame)
}

type blameReader struct {
	app    *app
	w      *workspace.Workspace
	parts  []string
	client *transport.Client
	visits int
}

func (b *blameReader) file(id string) (model.Commit, string, error) {
	b.visits++
	if b.visits > 100000 {
		return model.Commit{}, "", errors.New("blame history exceeds traversal limit")
	}
	c, err := b.w.Store.Commit(id)
	if err != nil {
		return c, "", err
	}
	tree := c.Tree
	for i, part := range b.parts {
		t, err := b.w.Store.Tree(tree)
		if err != nil {
			return c, "", err
		}
		at, ok := slices.BinarySearchFunc(t.Entries, part, func(e model.Entry, name string) int { return strings.Compare(e.Name, name) })
		if !ok || (t.Entries[at].Mode == "tree") != (i < len(b.parts)-1) {
			return c, "", nil
		}
		tree = t.Entries[at].ID
	}
	return c, tree, nil
}

func (b *blameReader) source(id string) ([]string, error) {
	o, err := b.w.Store.Get(id)
	if errors.Is(err, os.ErrNotExist) && !b.w.Store.Exists(id) {
		if b.client == nil {
			b.client, err = b.app.connect(b.w)
			if err != nil {
				return nil, err
			}
		}
		if err = syncer.Download(b.client, b.w.Store, []string{id}); err != nil {
			return nil, err
		}
		o, err = b.w.Store.Get(id)
	}
	if err != nil {
		return nil, err
	}
	if o.Type != "blob" {
		return nil, errors.New("expected file contents")
	}
	return diff.SourceLines(o.Data)
}

type blameLine struct {
	Line     int    `json:"line"`
	Text     string `json:"text"`
	Commit   string `json:"commit"`
	Original int    `json:"original"`
}
type blameCommit struct {
	Author  string `json:"author"`
	Time    string `json:"time"`
	Subject string `json:"subject"`
}

func blameMetadata(c model.Commit) blameCommit {
	subject, _, _ := strings.Cut(c.Message, "\n")
	return blameCommit{c.Author, c.Time, strings.Clone(subject)}
}

type blameResult struct {
	Revision string                 `json:"revision"`
	Path     string                 `json:"path"`
	Total    int                    `json:"total"`
	Lines    []blameLine            `json:"lines"`
	Commits  map[string]blameCommit `json:"commits"`
}

// Each selected line belongs to exactly one pending job. At a merge, give
// each parent in order only the lines that earlier parents didn't explain.
func (b *blameReader) trace(r *blameResult, blob string) error {
	type job struct {
		id, blob string
		indices  []int
	}
	indices := make([]int, len(r.Lines))
	for i := range indices {
		indices[i] = i
	}
	stack := []job{{r.Revision, blob, indices}}
	budget := model.MaxObject
	for len(stack) > 0 {
		j := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		c, err := b.w.Store.Commit(j.id)
		if err != nil {
			return err
		}
		var child []string
		for _, pid := range c.Parents {
			if len(j.indices) == 0 {
				break
			}
			_, prev, err := b.file(pid)
			if err != nil {
				return err
			}
			if prev == "" {
				continue
			}
			if prev == j.blob {
				stack = append(stack, job{pid, prev, j.indices})
				j.indices = nil
				break
			}
			if child == nil {
				child, err = b.source(j.blob)
				if err != nil {
					return err
				}
			}
			parent, err := b.source(prev)
			if err != nil {
				return err
			}
			changes, err := diff.LineChanges(parent, child)
			if err != nil {
				return err
			}
			var inherited []int
			remaining := j.indices[:0]
			delta := 0
			for _, i := range j.indices {
				l := &r.Lines[i]
				pos := l.Original - 1
				for len(changes) > 0 && changes[0].End <= pos {
					delta = changes[0].OldEnd - changes[0].End
					changes = changes[1:]
				}
				if len(changes) > 0 && changes[0].Start <= pos {
					remaining = append(remaining, i)
				} else {
					l.Original += delta
					inherited = append(inherited, i)
				}
			}
			j.indices = remaining
			if len(inherited) > 0 {
				stack = append(stack, job{pid, prev, inherited})
			}
		}
		if len(j.indices) > 0 {
			if _, ok := r.Commits[j.id]; !ok {
				meta := blameMetadata(c)
				budget -= len(meta.Author) + len(meta.Subject) + len(meta.Time)
				if budget < 0 {
					return errors.New("blame metadata exceeds limit; select fewer lines with -L")
				}
				r.Commits[j.id] = meta
			}
			for _, i := range j.indices {
				r.Lines[i].Commit = j.id
			}
		}
	}
	return nil
}

func (a *app) blame(w *workspace.Workspace, args []string) error {
	f := a.flags("blame")
	json := f.Bool("json", false, "emit structured output")
	history := f.Bool("history", false, "trace region changes along the first parent")
	limit := 20
	limitSet := false
	f.Func("n", "maximum history entries (1-1000)", func(s string) error {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 1000 {
			return errors.New("expected 1 to 1000 history entries")
		}
		limit, limitSet = n, true
		return nil
	})
	start, end := 0, -1
	f.Func("L", "one-based inclusive line range", func(value string) error {
		first, last, pair := strings.Cut(value, ",")
		if !pair {
			last = first
		}
		lo, e1 := strconv.Atoi(first)
		hi, e2 := strconv.Atoi(last)
		if end != -1 || e1 != nil || e2 != nil || lo < 1 || hi < lo {
			return errors.New("expected a single positive START[,END] range")
		}
		start, end = lo-1, hi
		return nil
	})
	var paths []string
	if err := parsePaths(f, args, &paths); err != nil {
		return err
	}
	pos := f.Args()
	if paths == nil && len(pos) > 0 {
		paths = pos[len(pos)-1:]
		pos = pos[:len(pos)-1]
	}
	if len(paths) != 1 || len(pos) > 1 || !model.ValidPath(paths[0]) || strings.Count(paths[0], "/") > 100 || !*history && limitSet {
		return errors.New("usage: crease " + blameUsage)
	}
	ref := "HEAD"
	if len(pos) > 0 {
		ref = pos[0]
	}
	id, err := resolve(w, ref)
	if err != nil {
		return err
	}
	if id == "" {
		return errors.New("revision has no commits yet")
	}
	b := blameReader{app: a, w: w, parts: strings.Split(paths[0], "/")}
	defer func() {
		if b.client != nil {
			b.client.Close()
		}
	}()
	c, blob, err := b.file(id)
	if err != nil {
		return err
	}
	if blob == "" {
		return fmt.Errorf("no file %q in this revision", paths[0])
	}
	lines, err := b.source(blob)
	if err != nil {
		return err
	}
	if end == -1 {
		end = len(lines)
	}
	if end > len(lines) {
		return fmt.Errorf("line range exceeds file length (%d lines)", len(lines))
	}
	if end-start > 10000 {
		return errors.New("select at most 10000 lines with -L")
	}
	if *history {
		return b.history(id, paths[0], c, blob, lines, start, end, limit, *json)
	}
	r := blameResult{id, paths[0], len(lines), make([]blameLine, end-start), map[string]blameCommit{}}
	for i := range r.Lines {
		n := start + i + 1
		r.Lines[i] = blameLine{n, strings.TrimSuffix(lines[n-1], "\n"), "", n}
	}
	if err = b.trace(&r, blob); err != nil {
		return err
	}
	if *json {
		return writeJSON(a.out, r)
	}
	for _, l := range r.Lines {
		m := r.Commits[l.Commit]
		if _, err = fmt.Fprintf(a.out, "%s (%.100s %.10s %d) %s\n", short(l.Commit), m.Author, m.Time, l.Line, l.Text); err != nil {
			return err
		}
	}
	return nil
}
