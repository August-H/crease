package cli

import (
	"errors"
	"flag"
	"fmt"

	"crease/internal/model"
	"crease/internal/workspace"
)

func expectID(f *flag.FlagSet, name string, target *string) {
	f.Func(name, "require this full ID", func(value string) error {
		if !model.ValidID(value) {
			return errors.New("expected a full ID")
		}
		*target = value
		return nil
	})
}

func addRefGuards(f *flag.FlagSet, w *workspace.Workspace) {
	f.Func("expect-head", "require this full commit ID or unborn", func(value string) error {
		if value == "" {
			return errors.New("expected a full commit ID or unborn")
		}
		return checkExpectedHead(w, value)
	})
	f.Func("expect-branch", "require this current branch", func(value string) error {
		if !model.ValidRef(value) {
			return errors.New("expected a valid branch name")
		}
		if branch := w.Branch(); branch != value {
			return fmt.Errorf("branch changed: expected %q, found %q", value, branch)
		}
		return nil
	})
}

// The workspace lock held by Run spans this check and the ensuing mutation.
// Do not accept symbolic refs or abbreviated IDs as preconditions.
func checkExpectedHead(w *workspace.Workspace, expected string) error {
	if expected == "" {
		return nil
	}
	if expected != "unborn" && !model.ValidID(expected) {
		return fmt.Errorf("--expect-head requires a full commit ID or unborn")
	}
	head, err := w.Head()
	if err != nil {
		return err
	}
	if head == "" {
		head = "unborn"
	}
	if expected != head {
		return fmt.Errorf("HEAD changed: expected %s, found %s", expected, head)
	}
	return nil
}
