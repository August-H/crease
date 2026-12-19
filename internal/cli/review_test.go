package cli_test

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"crease/internal/model"
	"crease/internal/protocol"
)

type reviewOutput struct {
	PR        *protocol.PR
	PRs       []protocol.PR
	Review    *protocol.Review
	Comments  []protocol.Comment
	Patch     string
	Job       *protocol.Job
	Names     []string
	Grants    []protocol.Grant
	NextAfter *int64 `json:"next_after"`
}

func reviewFixture(t *testing.T) (*fixture, string, string, string) {
	t.Helper()
	f := fixtureServer(t)
	dir := filepath.Join(f.root, "work")
	f.run(t, f.root, f.owner, "create", f.url, dir)
	put(t, dir, "file", "base\n")
	f.run(t, dir, f.owner, "add", ".")
	f.run(t, dir, f.owner, "commit", "-m", "base")
	f.run(t, dir, f.owner, "push")
	base := runLocalCLI(t, dir, "rev-parse", "HEAD")
	f.run(t, dir, f.owner, "switch", "-c", "feature")
	put(t, dir, "file", "feature\n")
	f.run(t, dir, f.owner, "commit", "-m", "feature")
	f.run(t, dir, f.owner, "push")
	head := runLocalCLI(t, dir, "rev-parse", "HEAD")
	return f, dir, base, head
}

func (f *fixture) reviewJSON(t *testing.T, dir string, who identity, args ...string) reviewOutput {
	t.Helper()
	out := f.run(t, dir, who, append(args, "--json")...)
	var result reviewOutput
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("crease %v: %v\n%s", args, err, out)
	}
	return result
}

func (f *fixture) awaitChecking(t *testing.T, dir string) reviewOutput {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		out := f.reviewJSON(t, dir, f.owner, "pr", "show", "1")
		if out.Review == nil || out.Review.Job == nil {
			t.Fatalf("missing review or job: %+v", out)
		}
		switch out.Review.Job.State {
		case "checking":
			return out
		case "failed", "merged":
			t.Fatalf("unexpected job state: %+v", out.Review.Job)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("never received a candidate")
	return reviewOutput{}
}

func TestProtectedReviewOverSSH(t *testing.T) {
	f, dir, base, head := reviewFixture(t)
	run := func(args ...string) reviewOutput { t.Helper(); return f.reviewJSON(t, dir, f.owner, args...) }
	reject := func(who identity, args ...string) {
		t.Helper()
		if out, err := f.try(t, dir, who, args...); err == nil {
			t.Fatalf("accepted %v: %s", args, out)
		}
	}
	if r := run("policy", "protect", "list"); r.Names == nil || len(r.Names) != 0 {
		t.Fatalf("default protections: %+v", r)
	}
	run("policy", "protect", "set", "main")
	reject(f.owner, "policy", "protect", "set", "not-yet-published")
	if r := run("policy", "protect"); !slices.Equal(r.Names, []string{"main"}) {
		t.Fatalf("protection lost: %+v", r)
	}
	f.run(t, dir, f.owner, "access", "grant", f.reader.pub, "--role", "write")
	if grants := run("access", "list").Grants; !slices.ContainsFunc(grants, func(g protocol.Grant) bool { return g.Role == "write" && g.Fingerprint != "" }) {
		t.Fatalf("missing writer: %+v", grants)
	}
	reject(f.reader, "policy", "protect", "clear")
	// Even the server owner cannot fast-forward a protected branch with push.
	other := filepath.Join(f.root, "main")
	f.run(t, f.root, f.owner, "clone", f.url, other)
	put(t, other, "file", "unreviewed\n")
	f.run(t, other, f.owner, "commit", "-m", "bypass")
	for _, who := range []identity{f.owner, f.reader} {
		if out, err := f.try(t, other, who, "push"); err == nil || !strings.Contains(err.Error(), "protected") {
			t.Fatalf("direct push: %q %v", out, err)
		}
	}
	reject(f.owner, "pr", "create", "--title", "Stale", "--expect-head", base)
	created := run("pr", "create", "--title", "Review", "--expect-head", head, "--body", "details")
	if created.PR == nil || created.PR.ID != 1 || created.PR.Head != head || created.PR.Base != base {
		t.Fatalf("creation: %+v", created.PR)
	}
	if r := run("pr", "list", "--limit", "1"); len(r.PRs) != 1 || r.NextAfter == nil || *r.NextAfter != 1 {
		t.Fatalf("list: %+v", r)
	}
	if r := run("pr", "list", "--after", "1"); r.PRs == nil || len(r.PRs) != 0 || r.NextAfter != nil {
		t.Fatalf("list end: %+v", r)
	}
	if r := run("pr", "diff", "1", "--expect-head", head); !strings.Contains(r.Patch, "+feature") || r.PR.Head != head {
		t.Fatalf("diff: %+v", r)
	}
	run("policy", "checks", "set", "tests")
	run("pr", "comment", "1", "--expect-head", head, "--body", "first")
	run("pr", "comment", "1", "--expect-head", head, "--body", "second")
	first := run("pr", "show", "1", "--limit", "1")
	if first.Review == nil || first.Review.Approvals != 0 || first.Review.CanEnqueue || first.Review.TargetHead != base || !first.Review.Protected || first.Review.Job != nil || len(first.Comments) != 1 || first.Comments[0].Body != "first" || first.NextAfter == nil || *first.NextAfter != 1 {
		t.Fatalf("before approval: %+v %+v", first, first.Review)
	}
	if r := run("pr", "show", "1", "--after", "1"); len(r.Comments) != 1 || r.Comments[0].Body != "second" || r.Comments[0].Head != head {
		t.Fatalf("second comment: %+v", r)
	}
	f.reviewJSON(t, dir, f.reader, "pr", "approve", "1", "--expect-head", head)
	if r := run("pr", "show", "1").Review; r.Approvals != 1 || !r.CanEnqueue || len(r.Checks) != 1 || r.Checks[0].Status != "pending" {
		t.Fatalf("approval missing: %+v", r)
	}
	f.run(t, dir, f.owner, "access", "grant", f.reader.pub, "--role", "read")
	if r := run("pr", "show", "1").Review; r.Approvals != 0 || r.CanEnqueue {
		t.Fatalf("revoked approval stands: %+v", r)
	}
	reject(f.reader, "pr", "approve", "1")
	run("pr", "approve", "1", "--expect-head", head)
	queued := run("pr", "merge", "1", "--expect-head", head)
	if queued.Job == nil || queued.Job.PR != 1 || queued.Job.ID != 1 {
		t.Fatalf("queue: %+v", queued)
	}
	waiting := f.awaitChecking(t, dir).Review
	reject(f.owner, "pr", "merge", "1", "--expect-head", head)
	candidate := waiting.Job.Head
	if !model.ValidID(candidate) || waiting.CanEnqueue || len(waiting.Checks) != 1 || waiting.Checks[0].Candidate != candidate {
		t.Fatalf("candidate: %+v", waiting)
	}
	reject(f.reader, "check", "1", "--name", "tests", "--head", candidate, "--status", "success")
	var report struct {
		Job   int64
		Check protocol.Check
	}
	must(t, json.Unmarshal([]byte(f.run(t, dir, f.owner, "check", "1", "--name", "tests", "--head", candidate, "--status", "success", "--json")), &report))
	if report.Job != 1 || report.Check.Candidate != candidate || report.Check.Status != "success" {
		t.Fatalf("report: %+v", report)
	}
	if j := run("job", "1", "--wait").Job; j == nil || j.State != "merged" || j.Head != candidate {
		t.Fatalf("job: %+v", j)
	}
	merged := run("pr", "show", "1")
	if merged.PR.State != "merged" || merged.Review.TargetHead != candidate || merged.Review.Checks[0].Status != "success" {
		t.Fatalf("after merge: %+v %+v", merged.PR, merged.Review)
	}
	var checks struct {
		Job    int64
		Checks []protocol.Check
	}
	must(t, json.Unmarshal([]byte(f.run(t, dir, f.owner, "check", "1", "--json")), &checks))
	if checks.Job != 1 || len(checks.Checks) != 1 || checks.Checks[0] != report.Check {
		t.Fatalf("checks: %+v", checks)
	}
	reject(f.owner, "pr", "close", "1")
	run("policy", "protect", "clear")
	f.run(t, dir, f.owner, "switch", "main")
	f.run(t, dir, f.owner, "pull")
	put(t, dir, "file", "allowed\n")
	f.run(t, dir, f.owner, "commit", "-m", "after unprotect")
	f.run(t, dir, f.owner, "push")
}

func TestPinnedReviewRejectsStaleHeadsAndClosesJobs(t *testing.T) {
	f, dir, _, head := reviewFixture(t)
	run := func(args ...string) reviewOutput { t.Helper(); return f.reviewJSON(t, dir, f.owner, args...) }
	run("pr", "create", "--title", "Stale")
	run("pr", "approve", "1", "--expect-head", head)
	put(t, dir, "file", "even newer\n")
	f.run(t, dir, f.owner, "commit", "-m", "new revision")
	f.run(t, dir, f.owner, "push")
	next := runLocalCLI(t, dir, "rev-parse", "HEAD")
	for _, op := range []string{"approve", "comment", "merge", "close", "show", "diff"} {
		args := []string{"pr", op, "1", "--expect-head", head, "--json"}
		if op == "comment" {
			args = append(args, "--body", "stale")
		}
		if out, err := f.try(t, dir, f.owner, args...); err == nil || out != "" || !strings.Contains(err.Error(), "changed") {
			t.Fatalf("stale %s: %q %v", op, out, err)
		}
	}
	stale := run("pr", "show", "1")
	if stale.PR.Head != next || stale.PR.State != "open" || stale.Review.Approvals != 0 || stale.Review.Job != nil || stale.Comments == nil || len(stale.Comments) != 0 {
		t.Fatalf("stale action leaked: %+v %+v", stale, stale.Review)
	}
	f.run(t, dir, f.owner, "access", "grant", f.reader.pub, "--role", "write")
	if _, err := f.try(t, dir, f.reader, "pr", "close", "1", "--expect-head", next); err == nil {
		t.Fatal("unrelated writer closed PR")
	}
	run("policy", "checks", "set", "tests")
	run("pr", "approve", "1", "--expect-head", next)
	run("pr", "merge", "1", "--expect-head", next)
	f.awaitChecking(t, dir)
	if p := run("pr", "close", "1", "--expect-head", next).PR; p.State != "closed" {
		t.Fatalf("close: %+v", p)
	}
	if j := run("job", "1").Job; j.State != "failed" || !strings.Contains(j.Message, "closed") {
		t.Fatalf("cancel: %+v", j)
	}
	if _, err := f.try(t, dir, f.owner, "pr", "merge", "1", "--expect-head", next); err == nil {
		t.Fatal("merged closed PR")
	}
}
