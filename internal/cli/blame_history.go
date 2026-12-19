package cli

import (
	"errors"
	"fmt"

	"crease/internal/diff"
	"crease/internal/model"
)

type region struct {
	Revision string `json:"revision"`
	Start    int    `json:"start"`
	End      int    `json:"end"`
}

type regionChange struct {
	region
	blameCommit
	Before *region `json:"before"`
}

func (b *blameReader) history(id, path string, c model.Commit, blob string, lines []string, start, end, limit int, json bool) error {
	result := struct {
		Revision string         `json:"revision"`
		Path     string         `json:"path"`
		History  []regionChange `json:"history"`
		Next     *region        `json:"next"`
	}{id, path, []regionChange{}, nil}
	budget := model.MaxObject
	for start < end {
		if len(result.History) == limit {
			result.Next = &region{id, start + 1, end}
			break
		}
		var pid, prev string
		var parent model.Commit
		var err error
		if len(c.Parents) > 0 {
			pid = c.Parents[0]
			parent, prev, err = b.file(pid)
			if err != nil {
				return err
			}
		}
		if prev == blob {
			id, c = pid, parent
			continue
		}
		var old []string
		if prev != "" {
			old, err = b.source(prev)
			if err != nil {
				return err
			}
		}
		changes, err := diff.LineChanges(old, lines)
		if err != nil {
			return err
		}
		lo, hi, changed := diff.ParentRegion(changes, start, end)
		if hi-lo > 10000 {
			return errors.New("predecessor region exceeds 10000 lines; select a smaller range with -L")
		}
		if changed {
			item := regionChange{region: region{id, start + 1, end}, blameCommit: blameMetadata(c)}
			budget -= len(item.Subject) + len(item.Author) + len(item.Time)
			if budget < 0 {
				return errors.New("history metadata exceeds limit; request fewer entries with -n")
			}
			if lo < hi {
				item.Before = &region{pid, lo + 1, hi}
			}
			result.History = append(result.History, item)
		}
		id, c, blob, lines, start, end = pid, parent, prev, old, lo, hi
	}
	if json {
		return writeJSON(b.app.out, result)
	}
	for _, item := range result.History {
		if _, err := fmt.Fprintf(b.app.out, "%s %d-%d %s\n", short(item.Revision), item.Start, item.End, item.Subject); err != nil {
			return err
		}
	}
	return nil
}
