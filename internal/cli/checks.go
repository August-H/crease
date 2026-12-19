package cli

import (
	"errors"
	"fmt"
	"slices"
	"strconv"

	"crease/internal/protocol"
	"crease/internal/workspace"
)

func (a *app) checks(command string, w *workspace.Workspace, args []string) error {
	f := a.flags(command)
	asJSON := f.Bool("json", false, "print policy or candidate checks as JSON")
	var q protocol.Request
	if command == "check" {
		f.StringVar(&q.Name, "name", "", "check name")
		f.StringVar(&q.Candidate, "head", "", "exact merge candidate commit ID")
		f.StringVar(&q.Status, "status", "", "pending, success, or failure")
	}
	if err := parse(f, args); err != nil {
		return err
	}
	usage := errors.New("usage: crease " + usages[command])
	if command == "policy" {
		if f.Arg(0) != "checks" && f.Arg(0) != "protect" {
			return usage
		}
		op := "policy"
		if f.Arg(0) == "protect" {
			op = "protect"
		}
		switch {
		case f.NArg() == 1 || (f.NArg() == 2 && f.Arg(1) == "list"):
			q.Op = op + "_get"
		case f.NArg() == 2 && f.Arg(1) == "clear":
			q.Op = op + "_set"
		case f.NArg() > 2 && f.Arg(1) == "set":
			q.Op = op + "_set"
			q.Names = slices.Clone(f.Args()[2:])
			slices.Sort(q.Names)
			q.Names = slices.Compact(q.Names)
		default:
			return usage
		}
	} else {
		id, err := strconv.ParseInt(f.Arg(0), 10, 64)
		if f.NArg() != 1 || err != nil || id < 1 {
			return usage
		}
		q.ID = id
		q.Op = "check_list"
		if q.Name != "" || q.Candidate != "" || q.Status != "" {
			if q.Name == "" || q.Candidate == "" || q.Status == "" {
				return usage
			}
			q.Op = "check_report"
		}
	}
	c, err := a.connect(w)
	if err != nil {
		return err
	}
	defer c.Close()
	if command == "policy" && f.Arg(0) == "protect" && !c.Capabilities[protocol.ReviewCapability] {
		return errors.New("server does not support branch protection; upgrade the Crease server")
	}
	res, err := c.Call(q)
	if err != nil {
		return err
	}
	if *asJSON {
		if command == "policy" {
			names := res.Names
			if q.Op == "policy_set" || q.Op == "protect_set" {
				names = q.Names
			}
			return writeJSON(a.out, map[string]any{"policy": f.Arg(0), "names": append([]string{}, names...)})
		}
		if q.Op == "check_report" {
			return writeJSON(a.out, map[string]any{"job": q.ID, "check": protocol.Check{Name: q.Name, Candidate: q.Candidate, Status: q.Status}})
		}
		return writeJSON(a.out, map[string]any{"job": q.ID, "checks": append([]protocol.Check{}, res.Checks...)})
	}
	for _, name := range res.Names {
		fmt.Fprintln(a.out, name)
	}
	for _, check := range res.Checks {
		fmt.Fprintf(a.out, "%s %s %s\n", check.Name, check.Status, check.Candidate)
	}
	return nil
}
