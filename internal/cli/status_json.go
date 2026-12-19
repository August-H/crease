package cli

import (
	"errors"
	"os"
	"strings"

	"crease/internal/workspace"
)

type statusReport struct {
	Branch   string          `json:"branch"`
	Head     string          `json:"head"`
	Clean    bool            `json:"clean"`
	Sparse   []string        `json:"sparse"`
	Upstream *statusUpstream `json:"upstream"`
	Merge    *statusMerge    `json:"merge"`
	Changes  []statusChange  `json:"changes"`
	Totals   statusTotals    `json:"totals"`
}

type statusUpstream struct {
	Ref    string `json:"ref"`
	Head   string `json:"head"`
	Ahead  *int   `json:"ahead"`
	Behind *int   `json:"behind"`
}

type statusMerge struct {
	Ref       string   `json:"ref"`
	Other     string   `json:"other"`
	Conflicts []string `json:"conflicts"`
}

type statusChange struct {
	Code string `json:"code"`
	Path string `json:"path"`
}

type statusTotals struct {
	Added     int `json:"added"`
	Modified  int `json:"modified"`
	Deleted   int `json:"deleted"`
	Untracked int `json:"untracked"`
}

func (a *app) statusJSON(w *workspace.Workspace, head string, changes []workspace.Change) error {
	pending, err := w.MergeState()
	if err != nil {
		return err
	}
	report := statusReport{
		Branch: w.Branch(), Head: head, Clean: len(changes) == 0 && pending == nil,
		Sparse: append([]string{}, w.Sparse()...), Changes: make([]statusChange, 0, len(changes)),
	}
	if pending != nil {
		report.Merge = &statusMerge{Ref: pending.Ref, Other: pending.Other, Conflicts: pending.Conflicts}
	}
	if ref := w.Config("upstream:" + report.Branch); ref != "" {
		report.Upstream, err = cachedUpstream(w, ref, head)
		if err != nil {
			return err
		}
	}
	for _, c := range changes {
		report.Changes = append(report.Changes, statusChange{Code: c.Code, Path: c.Path})
		switch c.Code {
		case "A":
			report.Totals.Added++
		case "M":
			report.Totals.Modified++
		case "D":
			report.Totals.Deleted++
		case "?":
			report.Totals.Untracked++
		}
	}
	return writeJSON(a.out, report)
}

// Count commits reachable from just one tip, including merged side branches.
// A configured upstream without a cached tip has unknown counts, not zero.
func cachedUpstream(w *workspace.Workspace, ref, head string) (*statusUpstream, error) {
	remote, err := remoteHead(w, strings.TrimPrefix(ref, "origin/"))
	if err != nil {
		return nil, err
	}
	up := &statusUpstream{Ref: ref, Head: remote}
	if remote == "" {
		return up, nil
	}
	ahead, behind := 0, 0
	if remote != head {
		// Fetch refreshes every advertised ref, but only the requested
		// branch's history. A known tip can still be unavailable offline.
		if _, err := w.Store.Kind(remote); errors.Is(err, os.ErrNotExist) {
			return up, nil
		} else if err != nil {
			return nil, err
		}
		localIDs, err := w.Store.Ancestors(head)
		if err != nil {
			return nil, err
		}
		remoteIDs, err := w.Store.Ancestors(remote)
		if err != nil {
			return nil, err
		}
		common := 0
		for id := range localIDs {
			if _, ok := remoteIDs[id]; ok {
				common++
			}
		}
		ahead, behind = len(localIDs)-common, len(remoteIDs)-common
	}
	up.Ahead, up.Behind = &ahead, &behind
	return up, nil
}
