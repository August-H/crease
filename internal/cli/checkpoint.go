package cli

import (
	"errors"
	"fmt"
	"strconv"

	"crease/internal/workspace"
)

func (a *app) checkpoint(w *workspace.Workspace, args []string) error {
	usage := errors.New("usage: crease checkpoint save [-m MESSAGE] | list | restore ID [--force] [--json]")
	if len(args) == 0 {
		return usage
	}
	f := a.flags("checkpoint " + args[0])
	asJSON := f.Bool("json", false, "emit checkpoint metadata as JSON")
	var message string
	var force bool
	switch args[0] {
	case "save":
		f.StringVar(&message, "m", "", "describe the checkpoint")
	case "restore":
		f.BoolVar(&force, "force", false, "discard current tracked changes")
	case "list":
	default:
		return usage
	}
	if err := parse(f, args[1:]); err != nil {
		return err
	}
	if args[0] != "restore" && f.NArg() != 0 {
		return usage
	}
	if args[0] == "list" {
		list, err := w.Checkpoints()
		if err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(a.out, map[string]any{"checkpoints": list})
		}
		for _, cp := range list {
			head := short(cp.Head)
			if head == "" {
				head = "unborn"
			}
			fmt.Fprintf(a.out, "%d  %s  %s@%s  %q\n", cp.ID, cp.Time, cp.Branch, head, cp.Message)
		}
		return nil
	}
	var cp workspace.Checkpoint
	var err error
	action := "Saved"
	if args[0] == "restore" {
		id, parseErr := strconv.ParseInt(f.Arg(0), 10, 64)
		if f.NArg() != 1 || parseErr != nil || id <= 0 {
			return errors.New("usage: crease checkpoint restore ID [--force] [--json]")
		}
		cp, err = w.RestoreCheckpoint(id, force)
		action = "Restored"
	} else {
		cp, err = w.SaveCheckpoint(message)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.out, cp)
	}
	fmt.Fprintf(a.out, "%s checkpoint %d on %s.\n", action, cp.ID, cp.Branch)
	return nil
}
