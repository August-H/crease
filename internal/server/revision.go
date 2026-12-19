package server

import (
	"database/sql"
	"errors"
	"fmt"

	"crease/internal/protocol"
)

// Keep the decision and the write under the same lock as publication of
// pushes and merges. A revision cannot be replaced after validation.
func (s *Server) reviewRevision(repo, actor string, q protocol.Request) (protocol.Response, error) {
	var out protocol.Response
	tx, err := s.DB.Begin()
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	p, err := readPR(tx, repo, q.ID)
	if err != nil {
		return out, err
	}
	out.PR = &p
	if q.Op == "pr_get" || q.Op == "pr_inspect" {
		if q.Op == "pr_inspect" {
			out.Review, err = s.reviewContext(tx, repo, p)
			if err != nil {
				return out, err
			}
		}
		out.Comments, err = readComments(tx, q)
		return out, err
	}

	if q.Op == "pr_merge" {
		if q.Token == "" {
			return out, errors.New("merge requires an idempotency token")
		}
		var replay protocol.Job
		var source string
		err = tx.QueryRow(`SELECT id,pr,state,message,head,source FROM jobs WHERE repo=? AND actor=? AND token=?`, repo, actor, q.Token).Scan(&replay.ID, &replay.PR, &replay.State, &replay.Message, &replay.Head, &source)
		if err == nil {
			if replay.PR != p.ID || q.Head != source {
				return out, errors.New("idempotency token belongs to another pull request or revision")
			}
			out.Job = &replay
			return out, nil
		}
		if err != sql.ErrNoRows {
			return out, err
		}
	}
	if p.State != "open" {
		return out, errors.New("pull request is not open")
	}
	if q.Head == "" || p.Head != q.Head {
		return out, errors.New("pull request changed; inspect the latest revision before acting")
	}

	switch q.Op {
	case "pr_approve":
		_, err = tx.Exec(`INSERT INTO approvals VALUES (?,?,?) ON CONFLICT(pr,actor) DO UPDATE SET head=excluded.head`, p.ID, actor, p.Head)
	case "pr_comment":
		if !validText(q.Body) {
			return out, errors.New("comment cannot be empty")
		}
		_, err = tx.Exec(`INSERT INTO comments(pr,actor,head,body,created) VALUES (?,?,?,?,?)`, p.ID, actor, p.Head, q.Body, now())
	case "pr_close":
		if actor != p.Author && actor != s.owner {
			var admin bool
			if err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM grants WHERE repo=? AND identity=? AND role='admin')`, repo, actor).Scan(&admin); err != nil {
				return out, err
			}
			if !admin {
				return out, errors.New("only the author or an administrator may close a pull request")
			}
		}
		if _, err = tx.Exec(`UPDATE prs SET state='closed' WHERE repo=? AND id=?`, repo, p.ID); err != nil {
			return out, err
		}
		_, err = tx.Exec(`UPDATE jobs SET state='failed',message='pull request closed' WHERE repo=? AND pr=? AND state IN ('queued','running','checking')`, repo, p.ID)
		p.State = "closed"
	case "pr_merge":
		var active int64
		err = tx.QueryRow(`SELECT id FROM jobs WHERE repo=? AND pr=? AND source=? AND state IN ('queued','running','checking') LIMIT 1`, repo, p.ID, p.Head).Scan(&active)
		if err == nil {
			return out, fmt.Errorf("merge already in progress; inspect job %d", active)
		}
		if err != sql.ErrNoRows {
			return out, err
		}
		result, e := tx.Exec(`INSERT INTO jobs(repo,pr,state,actor,token,source) VALUES (?,?,'queued',?,?,?)`, repo, p.ID, actor, q.Token, p.Head)
		if e != nil {
			return out, e
		}
		var id int64
		id, err = result.LastInsertId()
		out.Job = &protocol.Job{ID: id, PR: p.ID, State: "queued"}
	default:
		return out, errors.New("unsupported review operation")
	}
	if err != nil {
		return out, err
	}
	if err = tx.Commit(); err != nil {
		return out, err
	}
	if q.Op == "pr_merge" {
		select {
		case s.wake <- struct{}{}:
		default:
		}
	}
	return out, nil
}

func readComments(tx *sql.Tx, q protocol.Request) ([]protocol.Comment, error) {
	rows, err := tx.Query(`SELECT id,actor,head,body,created FROM comments WHERE pr=? AND id>? ORDER BY id LIMIT ?`, q.ID, q.Cursor, limit(q))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var comments []protocol.Comment
	size := 0
	for rows.Next() {
		var c protocol.Comment
		if err = rows.Scan(&c.ID, &c.Author, &c.Head, &c.Body, &c.Created); err != nil {
			return nil, err
		}
		size += len(c.Body)
		if size > 1<<20 {
			break
		}
		comments = append(comments, c)
	}
	return comments, rows.Err()
}

// Inspection and publication share eligibility rules. Revocation invalidates
// stale approvals and CI reports as soon as the administrator changes access.
func (s *Server) approvalCount(tx *sql.Tx, repo string, p protocol.PR) (int, error) {
	var count int
	err := tx.QueryRow(`SELECT count(*) FROM approvals a WHERE a.pr=? AND a.head=? AND
	  (a.actor=? OR EXISTS (SELECT 1 FROM grants g WHERE g.repo=? AND g.identity=a.actor AND g.role IN ('write','admin')))`, p.ID, p.Head, s.owner, repo).Scan(&count)
	return count, err
}

func (s *Server) requiredChecks(tx *sql.Tx, repo string, jobID int64, candidate string) ([]protocol.Check, error) {
	rows, err := tx.Query(`SELECT r.name,COALESCE(c.status,'pending') FROM required_checks r
	  LEFT JOIN checks c ON c.job=? AND c.candidate=? AND c.name=r.name
	    AND (c.actor=? OR EXISTS (SELECT 1 FROM grants g WHERE g.repo=r.repo AND g.identity=c.actor AND g.role='admin'))
	  WHERE r.repo=? ORDER BY r.name`, jobID, candidate, s.owner, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	checks := []protocol.Check{}
	for rows.Next() {
		check := protocol.Check{Candidate: candidate}
		if err = rows.Scan(&check.Name, &check.Status); err != nil {
			return nil, err
		}
		checks = append(checks, check)
	}
	return checks, rows.Err()
}

func (s *Server) reviewContext(tx *sql.Tx, repo string, p protocol.PR) (*protocol.Review, error) {
	var r protocol.Review
	err := tx.QueryRow(`SELECT head,EXISTS(SELECT 1 FROM protected_branches WHERE repo=? AND name=?) FROM refs WHERE repo=? AND name=?`, repo, p.Target, repo, p.Target).Scan(&r.TargetHead, &r.Protected)
	if err != nil {
		return nil, err
	}
	r.Approvals, err = s.approvalCount(tx, repo, p)
	if err != nil {
		return nil, err
	}

	var j protocol.Job
	var target, candidate string
	err = tx.QueryRow(`SELECT id,pr,state,message,head,target_head FROM jobs
	  WHERE repo=? AND pr=? AND source=? ORDER BY id DESC LIMIT 1`, repo, p.ID, p.Head).Scan(&j.ID, &j.PR, &j.State, &j.Message, &j.Head, &target)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err == nil {
		r.Job = &j
		// A target push invalidates the old CI candidate. Never present its
		// green checks as approvals of a new target.
		if target == r.TargetHead || j.State == "merged" {
			candidate = j.Head
		}
	}
	r.CanEnqueue = p.State == "open" && r.Approvals > 0 && (r.Job == nil || j.State == "failed")
	r.Checks, err = s.requiredChecks(tx, repo, j.ID, candidate)
	return &r, err
}
