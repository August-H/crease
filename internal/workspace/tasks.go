package workspace

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"crease/internal/model"
)

const taskSchema = `
CREATE TABLE IF NOT EXISTS tasks (name TEXT PRIMARY KEY, data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS task_events (id INTEGER PRIMARY KEY, name TEXT NOT NULL, data BLOB NOT NULL);
CREATE INDEX IF NOT EXISTS task_event_name ON task_events(name,id);
CREATE TABLE IF NOT EXISTS task_plans (candidate TEXT PRIMARY KEY, data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS task_checks (candidate TEXT NOT NULL, name TEXT NOT NULL, data BLOB NOT NULL, PRIMARY KEY(candidate,name));
`

type Task struct {
	Name     string   `json:"name"`
	Title    string   `json:"title"`
	Owner    string   `json:"owner"`
	Path     string   `json:"path"`
	Scope    []string `json:"scope"`
	Shared   bool     `json:"shared"`
	Required []string `json:"required"`
	Branch   string   `json:"branch"`
	Target   string   `json:"target"`
	Base     string   `json:"base"`
	After    string   `json:"after,omitempty"`
	Head     string   `json:"head"`
	Summary  string   `json:"summary"`
	State    string   `json:"state"`
	Updated  string   `json:"updated"`
	Landed   string   `json:"landed,omitempty"`
}

type Submission struct {
	Updated string `json:"updated"`
	Name    string `json:"name"`
	Head    string `json:"head"`
}

type TaskPlan struct {
	Candidate   string       `json:"candidate"`
	Branch      string       `json:"branch"`
	Head        string       `json:"head"`
	Submissions []Submission `json:"submissions"`
	Required    []string     `json:"required"`
}

type TaskCheck struct {
	RunID     string   `json:"run_id,omitempty"`
	Name      string   `json:"name"`
	Candidate string   `json:"candidate"`
	Command   []string `json:"command"`
	Status    string   `json:"status"`
	Time      string   `json:"time"`
}

func (w *Workspace) Task(name string) (Task, error) {
	var t Task
	var data []byte
	err := w.DB.QueryRow("SELECT data FROM tasks WHERE name=?", name).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return t, fmt.Errorf("unknown task %q", name)
	}
	if err == nil {
		err = json.Unmarshal(data, &t)
	}
	return t, err
}

func records[T any](db *sql.DB, query string, args ...any) ([]T, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var b []byte
		var item T
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (w *Workspace) Tasks() ([]Task, error) {
	return records[Task](w.DB, "SELECT data FROM tasks ORDER BY name")
}
func (w *Workspace) TaskEvents(name string) ([]Task, error) {
	return records[Task](w.DB, "SELECT data FROM task_events WHERE name=? ORDER BY id", name)
}

func saveTask(tx *sql.Tx, t *Task) error {
	t.Updated = time.Now().UTC().Format(time.RFC3339Nano)
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO tasks(name,data) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET data=excluded.data", t.Name, b); err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO task_events(name,data) VALUES(?,?)", t.Name, b)
	return err
}

// SaveTask records every handoff in the same transaction as the current state.
// The workspace lock spans all validation and publication.
func (w *Workspace) SaveTask(t *Task) error {
	tx, err := w.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := saveTask(tx, t); err != nil {
		return err
	}
	return tx.Commit()
}

func (w *Workspace) SaveTaskPlan(p TaskPlan) error {
	if err := w.Store.Flush(); err != nil {
		return err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = w.DB.Exec("INSERT INTO task_plans(candidate,data) VALUES(?,?) ON CONFLICT(candidate) DO NOTHING", p.Candidate, b)
	return err
}
func (w *Workspace) TaskPlan(id string) (TaskPlan, error) {
	var p TaskPlan
	if !model.ValidID(id) {
		return p, errors.New("expected the full task candidate ID")
	}
	var b []byte
	err := w.DB.QueryRow("SELECT data FROM task_plans WHERE candidate=?", id).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return p, errors.New("unknown task candidate; run crease task plan")
	}
	if err == nil {
		err = json.Unmarshal(b, &p)
	}
	if err == nil && (p.Candidate != id || len(p.Submissions) == 0) {
		err = errors.New("invalid task plan")
	}
	return p, err
}

// StartTaskCheck supersedes any previous run before releasing the workspace.
func (w *Workspace) StartTaskCheck(c *TaskCheck) error {
	c.RunID = rand.Text()
	c.Status = "running"
	c.Time = time.Now().UTC().Format(time.RFC3339Nano)
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = w.DB.Exec("INSERT INTO task_checks(candidate,name,data) VALUES(?,?,?) ON CONFLICT(candidate,name) DO UPDATE SET data=excluded.data", c.Candidate, c.Name, b)
	return err
}

// FinishTaskCheck compares the complete running record, including its random
// run ID. An older process cannot publish over a newer run of the same name.
func (w *Workspace) FinishTaskCheck(c *TaskCheck, passed bool) error {
	if c.RunID == "" || c.Status != "running" {
		return errors.New("expected a running task check")
	}
	running, err := json.Marshal(c)
	if err != nil {
		return err
	}
	c.Time = time.Now().UTC().Format(time.RFC3339Nano)
	c.Status = "failed"
	if passed {
		c.Status = "passed"
	}
	result, err := json.Marshal(c)
	if err != nil {
		return err
	}
	res, err := w.DB.Exec("UPDATE task_checks SET data=? WHERE candidate=? AND name=? AND data=?", result, c.Candidate, c.Name, running)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("check %q was superseded; result discarded", c.Name)
	}
	return nil
}

func (w *Workspace) TaskChecks(id string) ([]TaskCheck, error) {
	return records[TaskCheck](w.DB, "SELECT data FROM task_checks WHERE candidate=? ORDER BY name", id)
}

// CheckTaskPlan validates the original target and the exact submitted tips.
// Recovery can replay a completed transaction after a crash during journal removal.
func (w *Workspace) CheckTaskPlan(p TaskPlan, requireChecks bool) ([]Task, error) {
	head, err := w.Head()
	if err != nil {
		return nil, err
	}
	if w.Branch() != p.Branch || head != p.Head && head != p.Candidate {
		return nil, errors.New("task target changed; review a new plan")
	}
	var tasks []Task
	for _, s := range p.Submissions {
		t, err := w.Task(s.Name)
		if err != nil {
			return nil, err
		}
		if t.Target != p.Branch || t.Head != s.Head || (head == p.Head && (t.State != "submitted" || t.Updated != s.Updated)) || (head == p.Candidate && (t.State != "landed" || t.Landed != p.Candidate)) {
			return nil, fmt.Errorf("submission changed for %q; review a new plan", s.Name)
		}
		tasks = append(tasks, t)
	}
	if requireChecks && head != p.Candidate {
		checks, err := w.TaskChecks(p.Candidate)
		if err != nil {
			return nil, err
		}
		var passed []string
		for _, c := range checks {
			if c.Status != "passed" {
				return nil, fmt.Errorf("check %q has not passed for this candidate", c.Name)
			}
			passed = append(passed, c.Name)
		}
		for _, name := range p.Required {
			if !slices.Contains(passed, name) {
				return nil, fmt.Errorf("missing required check %q for this candidate", name)
			}
		}
	}
	return tasks, nil
}

func (w *Workspace) LandTasks(p TaskPlan) error {
	if _, err := w.CheckTaskPlan(p, true); err != nil {
		return err
	}
	head, err := w.Head()
	if err != nil || head == p.Candidate {
		return err
	}
	return w.checkout(p.Branch, p.Candidate, true, false, w.Sparse(), checkoutOptions{landing: true})
}

func (w *Workspace) landingTasks(j Journal) ([]Task, error) {
	if !j.Landing {
		return nil, nil
	}
	if !j.Move || j.Merge != nil || j.Checkpoint != 0 {
		return nil, errors.New("invalid task checkout")
	}
	p, err := w.TaskPlan(j.Head)
	if err != nil {
		return nil, err
	}
	if j.Branch != p.Branch {
		return nil, errors.New("task landing target changed")
	}
	return w.CheckTaskPlan(p, true)
}
