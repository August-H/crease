package cli

import (
	"fmt"
	"strings"
)

var usages = map[string]string{
	"pr":         "pr create [--base BRANCH] --title TITLE [--body TEXT] [--expect-head ID] [--json]\n       crease pr list [--after ID] [--limit N] [--json]\n       crease pr show ID [--after ID] [--limit N] [--expect-head ID] [--json]\n       crease pr diff|approve|close ID [--expect-head ID] [--json]\n       crease pr comment ID --body TEXT [--expect-head ID] [--json]\n       crease pr merge ID [--wait] [--expect-head ID] [--json]\n\nUse the full published source commit ID to pin a reviewed revision.",
	"job":        "job ID [--wait] [--json]",
	"policy":     "policy checks|protect [list|set NAME...|clear] [--json]\n\nAdmins can replace the required checks or the set of protected branches. Protected branches require pull requests.",
	"check":      "check JOB [--name NAME --head CANDIDATE --status pending|success|failure] [--json]",
	"version":    "version [--json]",
	"worktree":   "worktree add -b NAME DIRECTORY [REF] [--json]\n       crease worktree collect DIRECTORY [--expect-head ID] [--expect-previous ID] [--json]\n\nAdd uses a new directory outside the repository. Collect imports commits only. It leaves the current checkout unchanged.",
	"key":        "key [show|share|copy|fingerprint]\n       crease key init [--file PRIVATE_KEY_FILE] [--comment TEXT]\n       crease key use PRIVATE_KEY_FILE\n\nshare prints and copies only the public key. The private key stays on this computer.",
	"access":     "access grant [PUBLIC_KEY|FILE|-] [--clipboard] [--role read|write|admin] [--json]\n       crease access revoke [PUBLIC_KEY|FILE|-] [--clipboard] [--json]\n       crease access list [--json]\n\nOmit the key to paste a public key interactively. The default role is read.",
	"init":       "init [-b BRANCH] [-q] [DIRECTORY]",
	"add":        "add [-A|--all] [--] PATH...",
	"status":     "status [-sb] [--porcelain[=v1]] [-z] | --json",
	"commit":     "commit [-a|--all] [-q|--json] (-m MESSAGE | --dry-run [--patch]) [--expect-branch NAME] [--expect-head ID|unborn] [--expect-tree ID] [--expect-plan ID] [--hunk ID ...] [-- PATH...]\n\nUse hunks -- FILE to review IDs. Repeat --hunk ID with one file after --.",
	"checkpoint": "checkpoint save [-m MESSAGE] [--json]\n       crease checkpoint list [--json]\n       crease checkpoint restore ID [--force] [--json]\n\nRestore requires the same branch, HEAD and sparse paths. --force discards current tracked changes.",
	"log":        "log [--full-history] [--oneline|--json] [--decorate|--no-decorate] [-n COUNT] [REF]",
	"diff":       "diff [--stat|--name-only|--name-status|--json] [--exit-code] [REF [REF]] [-- PATH...]",
	"show":       "show [--json] [REF] | REF:PATH",
	"branch":     "branch [-v|--json] | NAME [START-POINT] | -m [OLD] NEW | -d|-D NAME",
	"reflog":     "reflog [--json] [-n COUNT] [BRANCH]",
	"switch":     "switch BRANCH | -c NAME [START-POINT]",
	"checkout":   "checkout BRANCH | -b NAME [START-POINT]",
	"remote":     "remote [-v] | add origin URL | set-url origin URL | get-url origin | remove origin",
	"config":     "config [--get] user.name|user.email|author [VALUE]",
	"push":       "push [-u|--set-upstream] [-q|--json] [--expect-branch NAME] [--expect-head ID|unborn] [--expect-remote ID|unborn] [origin [BRANCH]]\n\nRequire the cached origin tip before pushing. Use unborn for a new branch.",
	"pull":       "pull [--ff-only] [--full] [-q|--json] [--expect-branch NAME] [--expect-head ID|unborn] [--expect-remote ID] [origin [BRANCH]]\n\nCheck the fetched tip before checkout. A mismatch still refreshes cached refs and FETCH_HEAD.",
	"fetch":      "fetch [--full] [-q|--json] [origin [BRANCH]]\n       crease fetch --commit ID [--full] [-q|--json] [origin]",
	"clone":      "clone URL [DIRECTORY] [--branch BRANCH] [--paths DIR,DIR] [--full]",
	"create":     "create URL [DIRECTORY]\n\nUse . as DIRECTORY to connect an existing local Crease repository.",
	"rm":         "rm --cached [--] PATH...",
	"restore":    "restore [REF] [--force]",
	"merge":      "merge [--dry-run [--json]] [--expect-branch NAME] [--expect-head ID|unborn] REF | --continue | --abort",
	"rev-parse":  "rev-parse [--short] HEAD|REF | --show-toplevel | --is-inside-work-tree",
	"fsck":       "fsck [--json]\n\nVerify all local branches offline, plus task bases, submissions, candidates and checkpoints.\nUnfetched historical and unselected sparse blobs are reported as deferred without network access.",
}

func (a *app) printHelp(command string) error {
	if command == "" {
		fmt.Fprint(a.out, fullHelp())
		return nil
	}
	if usage, ok := usages[command]; ok {
		fmt.Fprintf(a.out, "usage: crease %s\n", usage)
		if command == "add" || command == "commit" || command == "status" {
			fmt.Fprintln(a.out, "\nCrease commits all tracked changes by default. Use commit -- PATH... to limit the scope. There is no separate staging area.")
		}
		return nil
	}
	if strings.Contains(" serve access pr job policy check backup restore-server sparse monitor recover untrack version ", " "+command+" ") {
		fmt.Fprint(a.out, fullHelp())
		return nil
	}
	return fmt.Errorf("'%s' is not a crease command. See 'crease --help'", command)
}

// Derive the machine-readable command reference from the same usage lines as
// help so agents can discover the supported flag combinations offline.
func jsonCommands() map[string]string {
	commands := make(map[string]string)
	for name, usage := range usages {
		if strings.Contains(usage, "--json") {
			commands[name], _, _ = strings.Cut(usage, "\n\n")
		}
	}
	return commands
}
