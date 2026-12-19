package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestTaskLandingRecovery(t *testing.T) {
	for _, stage := range []string{"journal", "files", "published"} {
		t.Run(stage, func(t *testing.T) {
			w := initWorkspace(t)
			write(t, w, "file", "original")
			check(t, w.Add([]string{"."}, w.Root))
			base := commit(t, w, "initial")
			check(t, w.CreateBranch("worker"))
			check(t, w.Switch("worker"))
			write(t, w, "file", "reviewed")
			target := commit(t, w, "implement")
			check(t, w.Switch("main"))
			task := Task{Name: "one", Head: target, Base: base, Target: "main", State: "submitted"}
			check(t, w.SaveTask(&task))
			plan := TaskPlan{Candidate: target, Branch: "main", Head: base, Submissions: []Submission{{Name: task.Name, Head: target, Updated: task.Updated}}}
			check(t, w.SaveTaskPlan(plan))
			stop := errors.New("injected crash")
			crash := func() error { return stop }
			switch stage {
			case "journal":
				w.afterJournal = crash
			case "files":
				w.afterRemove = crash
			case "published":
				w.beforeRemoveJournal = crash
			}
			if err := w.LandTasks(plan); !errors.Is(err, stop) {
				t.Fatalf("expected interruption, got %v", err)
			}
			w.afterJournal, w.afterRemove, w.beforeRemoveJournal = nil, nil, nil
			head, err := w.Head()
			check(t, err)
			current, err := w.Task(task.Name)
			check(t, err)
			if (head == target) != (current.State == "landed") {
				t.Fatal("branch and task disagree")
			}
			check(t, w.Recover())
			check(t, w.LandTasks(plan))
			events, err := w.TaskEvents(task.Name)
			check(t, err)
			if len(events) != 2 || events[1].State != "landed" || events[1].Landed != target {
				t.Fatal(events)
			}
			var n int
			check(t, w.DB.QueryRow("SELECT COUNT(*) FROM movements WHERE branch='main' AND head=?", target).Scan(&n))
			if n != 1 {
				t.Fatalf("recorded %d movements", n)
			}
			data, err := os.ReadFile(filepath.Join(w.Root, "file"))
			check(t, err)
			if string(data) != "reviewed" {
				t.Fatal("candidate not restored")
			}
		})
	}
}
