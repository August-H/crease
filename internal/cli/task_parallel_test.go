package cli_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"crease/internal/cli"
	"crease/internal/workspace"
)

// Exercise the CLI and the candidate command in separate processes. The
// candidate signals readiness only once it is executing outside the lock.
func TestParallelCheckProcess(t *testing.T) {
	gate := os.Getenv("CREASE_TEST_GATE")
	if gate == "" {
		return
	}
	if id := os.Getenv("CREASE_TEST_PLAN"); os.Getenv("CREASE_CANDIDATE") != id {
		exe, err := os.Executable()
		must(t, err)
		args := []string{"task", "check", id, "--name", os.Getenv("CREASE_TEST_NAME"), "--timeout", "30s", "--", exe, "-test.run=^TestParallelCheckProcess$"}
		must(t, cli.Run(args, nil, os.Stdout, os.Stderr, "test"))
		return
	}
	must(t, os.WriteFile(gate+".ready", nil, 0600))
	for {
		b, err := os.ReadFile(gate)
		if err == nil && len(b) > 0 {
			if string(b) == "fail" {
				t.Fatal("deliberate failure")
			}
			return
		}
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func startParallelCheck(t *testing.T, dir, candidate, name string) func(string, string) {
	t.Helper()
	exe, err := os.Executable()
	must(t, err)
	gate := filepath.Join(t.TempDir(), "finish")
	cmd := exec.Command(exe, "-test.run=^TestParallelCheckProcess$")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "CREASE_CANDIDATE=", "CREASE_TEST_GATE="+gate, "CREASE_TEST_PLAN="+candidate, "CREASE_TEST_NAME="+name)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	must(t, cmd.Start())
	done := make(chan struct{})
	go func() {
		err = cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() {
		_ = os.WriteFile(gate, []byte("pass"), 0600)
		<-done
	})
	for deadline := time.Now().Add(15 * time.Second); ; {
		if _, e := os.Stat(gate + ".ready"); e == nil {
			break
		}
		select {
		case <-done:
			t.Fatalf("check exited before starting: %v %s", err, &output)
		case <-time.After(10 * time.Millisecond):
			if time.Now().After(deadline) {
				t.Fatal("check did not start")
			}
		}
	}
	return func(result, wantErr string) {
		t.Helper()
		must(t, os.WriteFile(gate, []byte(result), 0600))
		<-done
		if (err != nil) != (wantErr != "") || !strings.Contains(output.String(), wantErr) {
			t.Fatalf("expected %q, got %v %s", wantErr, err, &output)
		}
	}
}

func TestParallelCandidateChecks(t *testing.T) {
	dir := taskRepo(t)
	task := taskJSON[workspace.Task](t, dir, "start", "api", "--require", "unit", "--", "api")
	taskEdit(t, task.Path, "api", "ready")
	runLocalCLI(t, dir, "task", "submit", "api")
	id := taskJSON[workspace.TaskPlan](t, dir, "plan", "api").Candidate
	checks := func() []workspace.TaskCheck {
		return taskJSON[struct{ Checks []workspace.TaskCheck }](t, dir, "checks", id).Checks
	}

	first := startParallelCheck(t, dir, id, "unit")
	lint := startParallelCheck(t, dir, id, "lint")
	runLocalCLI(t, dir, "status", "--json")
	runLocalCLI(t, dir, "task", "submit", "api")
	current := checks()
	if len(current) != 2 || current[0].Status != "running" || current[1].Status != "running" || current[1].RunID == "" {
		t.Fatal(current)
	}
	lint("pass", "")
	taskReject(t, dir, "has not passed", "land", id)
	second := startParallelCheck(t, dir, id, "unit")
	second("fail", "deliberate failure")
	first("pass", "superseded")
	if got := checks()[1]; got.Status != "failed" || got.RunID == current[1].RunID {
		t.Fatal(got)
	}
	taskReject(t, dir, "has not passed", "land", id)
	startParallelCheck(t, dir, id, "unit")("pass", "")
	runLocalCLI(t, dir, "task", "land", id)
}

func TestParallelCheckReplacedCoordinator(t *testing.T) {
	dir := taskRepo(t)
	task := taskJSON[workspace.Task](t, dir, "start", "api", "--", "api")
	taskEdit(t, task.Path, "api", "ready")
	runLocalCLI(t, dir, "task", "submit", "api")
	id := taskJSON[workspace.TaskPlan](t, dir, "plan", "api").Candidate
	finish := startParallelCheck(t, dir, id, "unit")

	// Even an exact copy containing the same running record is a different
	// coordinator. The old process must not turn that record into a pass.
	db := filepath.Join(dir, ".crease", "state.db")
	data, err := os.ReadFile(db)
	must(t, err)
	must(t, os.Rename(db, db+".original"))
	must(t, os.WriteFile(db, data, 0600))
	finish("pass", "coordinator replaced")
	taskReject(t, dir, "has not passed", "land", id)
}
