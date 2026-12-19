package cli

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"crease/internal/workspace"
)

// Each command group declares its usage and handler together. Local commands
// run under the usual workspace lock after journal recovery checks. Standalone
// servers open a fresh workspace for each request.
type commandGroup struct {
	summary    string
	local      func(*app, *workspace.Workspace, []string) error
	standalone func(*app, []string, string) error
}

var groups = map[string]commandGroup{}

func registerLocal(name, usage, summary string, run func(*app, *workspace.Workspace, []string) error) {
	registerGroup(name, usage, commandGroup{summary: summary, local: run})
}
func registerStandalone(name, usage, summary string, run func(*app, []string, string) error) {
	registerGroup(name, usage, commandGroup{summary: summary, standalone: run})
}
func registerGroup(name, usage string, group commandGroup) {
	if _, ok := usages[name]; ok {
		panic("duplicate CLI command: " + name)
	}
	groups[name], usages[name] = group, usage
}

func fullHelp() string {
	if len(groups) == 0 {
		return help
	}
	var b strings.Builder
	b.WriteString("Additional commands:\n")
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		fmt.Fprintf(&b, "  %-32s %s\n", name, groups[name].summary)
	}
	return strings.Replace(help, "Remote commands:", b.String()+"\nRemote commands:", 1)
}
