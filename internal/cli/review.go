package cli

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"crease/internal/protocol"
	"crease/internal/transport"
	"crease/internal/workspace"
)

func requestToken(w *workspace.Workspace, q protocol.Request) (string, error) {
	b, _ := json.Marshal(q)
	key := "pending:" + q.Op
	var old struct {
		Request string
		Token   string
	}
	_ = json.Unmarshal([]byte(w.Config(key)), &old)
	if old.Request == string(b) && old.Token != "" {
		return old.Token, nil
	}
	var random [16]byte
	if _, e := rand.Read(random[:]); e != nil {
		return "", e
	}
	old.Request = string(b)
	old.Token = hex.EncodeToString(random[:])
	raw, _ := json.Marshal(old)
	return old.Token, w.SetConfig(key, string(raw))
}

func (a *app) pr(w *workspace.Workspace, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: crease " + usages["pr"])
	}
	op := args[0]
	f := a.flags("pr " + op)
	asJSON := f.Bool("json", false, "print structured review data")
	q := protocol.Request{Op: "pr_" + op}
	var wait bool
	if op != "list" {
		expectID(f, "expect-head", &q.Head)
	}
	switch op {
	case "create":
		q.Source = w.Branch()
		f.StringVar(&q.Target, "base", "main", "target branch")
		f.StringVar(&q.Title, "title", "", "pull request title")
		f.StringVar(&q.Body, "body", "", "description")
	case "list", "show":
		if op == "show" {
			q.Op = "pr_get"
		}
		f.Int64Var(&q.Cursor, "after", 0, "pagination cursor")
		f.IntVar(&q.Limit, "limit", 50, "page size, up to 100")
	case "comment":
		f.StringVar(&q.Body, "body", "", "comment")
	case "merge":
		f.BoolVar(&wait, "wait", false, "wait for the merge job")
	case "diff", "approve", "close":
	default:
		return errors.New("unknown pull request command")
	}
	if err := parse(f, args[1:]); err != nil {
		return err
	}
	if (op == "list" || op == "show") && (q.Cursor < 0 || q.Limit < 1 || q.Limit > 100) {
		return errors.New("use a nonnegative cursor and a page size between 1 and 100")
	}
	if op == "create" || op == "list" {
		if f.NArg() != 0 {
			return fmt.Errorf("pr %s takes flags only", op)
		}
	} else {
		id, err := strconv.ParseInt(f.Arg(0), 10, 64)
		if f.NArg() != 1 || err != nil || id < 1 {
			return errors.New("provide one positive pull request ID")
		}
		q.ID = id
	}
	c, err := a.connect(w)
	if err != nil {
		return err
	}
	defer c.Close()
	extended := c.Capabilities[protocol.ReviewCapability]
	if op == "show" && extended {
		q.Op = "pr_inspect"
	}
	// Original v1 servers ignored the source guard on create and permitted
	// comments against older revisions. Never silently weaken an explicit pin.
	if !extended && (op == "close" || (q.Head != "" && (op == "create" || op == "comment"))) {
		return errors.New("server does not support this guarded review operation; upgrade the Crease server")
	}
	if q.Head == "" && (op == "approve" || op == "comment" || op == "merge" || op == "close") {
		res, err := c.Call(protocol.Request{Op: "pr_get", ID: q.ID, Limit: 1})
		if err != nil {
			return err
		}
		if res.PR == nil {
			return errors.New("server omitted pull request")
		}
		q.Head = res.PR.Head
	}
	if op == "create" || op == "merge" {
		q.Token, err = requestToken(w, q)
		if err != nil {
			return err
		}
	}
	res, err := c.Call(q)
	if err != nil {
		return err
	}
	if op != "list" && res.PR == nil {
		return errors.New("server omitted pull request")
	}
	if q.Head != "" && q.Head != res.PR.Head {
		return errors.New("pull request changed; review the latest revision")
	}
	if op == "merge" && res.Job == nil {
		return errors.New("server omitted merge job")
	}
	if q.Token != "" {
		_ = w.SetConfig("pending:"+q.Op, "")
	}
	if !*asJSON {
		a.printReview(op, res)
	}
	if wait {
		res.Job, err = waitForJob(c, res.Job)
		if err != nil {
			return err
		}
		if res.Job.State == "merged" {
			res.PR.State = "merged"
		}
	}
	if *asJSON {
		if err := writeJSON(a.out, reviewResult(op, res)); err != nil {
			return err
		}
	}
	if wait {
		if res.Job.State == "failed" {
			return errors.New(res.Job.Message)
		}
		if !*asJSON {
			fmt.Fprintln(a.out, "Merged", short(res.Job.Head))
		}
	}
	return nil
}

func reviewResult(op string, res protocol.Response) map[string]any {
	if op == "list" {
		prs := append([]protocol.PR{}, res.PRs...)
		var after *int64
		if len(prs) > 0 {
			after = &prs[len(prs)-1].ID
		}
		return map[string]any{"prs": prs, "next_after": after}
	}
	out := map[string]any{"pr": res.PR}
	switch op {
	case "show":
		comments := append([]protocol.Comment{}, res.Comments...)
		var after *int64
		if len(comments) > 0 {
			after = &comments[len(comments)-1].ID
		}
		out["comments"], out["next_after"], out["review"] = comments, after, res.Review
	case "diff":
		out["patch"] = res.Text
	case "merge":
		out["job"] = res.Job
	}
	return out
}

func (a *app) printReview(op string, res protocol.Response) {
	if p := res.PR; p != nil && op != "diff" {
		fmt.Fprintf(a.out, "#%d %s [%s] %s -> %s (%s)\n", p.ID, p.Title, p.State, p.Source, p.Target, short(p.Head))
		if op == "show" {
			fmt.Fprintln(a.out, p.Body)
			if r := res.Review; r != nil {
				fmt.Fprintf(a.out, "Head: %s\nTarget: %s (protected: %t)\nCurrent approvals: %d\n", p.Head, r.TargetHead, r.Protected, r.Approvals)
				if j := r.Job; j != nil {
					fmt.Fprintf(a.out, "job %d: %s %s\n", j.ID, j.State, j.Message)
				}
				for _, check := range r.Checks {
					fmt.Fprintf(a.out, "check %s: %s %s\n", check.Name, check.Status, short(check.Candidate))
				}
			}
			for _, comment := range res.Comments {
				fmt.Fprintf(a.out, "comment %d by %s at %s\n%s\n", comment.ID, comment.Author, short(comment.Head), comment.Body)
			}
		}
	}
	for _, p := range res.PRs {
		fmt.Fprintf(a.out, "#%d [%s] %s\n", p.ID, p.State, p.Title)
	}
	if res.Text != "" {
		fmt.Fprint(a.out, res.Text)
	}
	if res.Job != nil {
		fmt.Fprintf(a.out, "job %d: %s\n", res.Job.ID, res.Job.State)
	}
}

func waitForJob(c *transport.Client, job *protocol.Job) (*protocol.Job, error) {
	deadline := time.Now().Add(2 * time.Minute)
	for job != nil {
		if job.State == "merged" || job.State == "failed" {
			return job, nil
		}
		if !time.Now().Before(deadline) {
			return nil, fmt.Errorf("merge is still queued; use crease job %d to check progress", job.ID)
		}
		time.Sleep(100 * time.Millisecond)
		res, err := c.Call(protocol.Request{Op: "job_get", ID: job.ID})
		if err != nil {
			return nil, err
		}
		job = res.Job
	}
	return nil, errors.New("server omitted merge job")
}

func (a *app) job(w *workspace.Workspace, args []string) error {
	f := a.flags("job")
	asJSON := f.Bool("json", false, "print the job as JSON")
	wait := f.Bool("wait", false, "wait for a terminal state")
	if err := parse(f, args); err != nil {
		return err
	}
	id, err := strconv.ParseInt(f.Arg(0), 10, 64)
	if f.NArg() != 1 || err != nil || id < 1 {
		return errors.New("usage: crease " + usages["job"])
	}
	c, err := a.connect(w)
	if err != nil {
		return err
	}
	defer c.Close()
	res, err := c.Call(protocol.Request{Op: "job_get", ID: id})
	if err != nil {
		return err
	}
	job := res.Job
	if job == nil {
		return errors.New("server omitted merge job")
	}
	if *wait {
		job, err = waitForJob(c, job)
		if err != nil {
			return err
		}
	}
	if *asJSON {
		if err = writeJSON(a.out, map[string]any{"job": job}); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(a.out, "job %d: %s %s\nCandidate: %s\n", job.ID, job.State, job.Message, job.Head)
	}
	if *wait && job.State == "failed" {
		return errors.New(job.Message)
	}
	return nil
}
