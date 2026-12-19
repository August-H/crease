package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"crease/internal/workspace"
)

func TestCheckpointCLI(t *testing.T) {
	root := t.TempDir()
	mustCLI(t, root, "init")
	if got := strings.TrimSpace(mustCLI(t, root, "checkpoint", "list", "--json")); got != `{"checkpoints":[]}` {
		t.Fatalf("empty list: %s", got)
	}
	before := readRepoMeta(t, root)
	put(t, root, "work", "one")
	mustCLI(t, root, "add", "work")
	var first workspace.Checkpoint
	must(t, json.Unmarshal([]byte(mustCLI(t, root, "checkpoint", "save", "--json", "-m", "first\nline")), &first))
	if first.ID <= 0 || first.Head != "" || first.Branch != "main" || first.Sparse == nil || first.Message != "first\nline" || first.Time == "" {
		t.Fatalf("bad metadata: %+v", first)
	}
	put(t, root, "work", "two")
	mustCLI(t, root, "checkpoint", "save")
	if got := mustCLI(t, root, "checkpoint", "list"); !strings.Contains(got, `"first\nline"`) {
		t.Fatalf("unquoted message: %q", got)
	}
	var list struct {
		Checkpoints []workspace.Checkpoint `json:"checkpoints"`
	}
	must(t, json.Unmarshal([]byte(mustCLI(t, root, "checkpoint", "list", "--json")), &list))
	if len(list.Checkpoints) != 2 || list.Checkpoints[0].ID <= first.ID || !reflect.DeepEqual(first, list.Checkpoints[1]) {
		t.Fatalf("unexpected checkpoint order: %+v", list)
	}
	id := strconv.FormatInt(first.ID, 10)
	for _, args := range [][]string{
		{}, {"save", "extra"}, {"list", "--force"}, {"restore", "0"}, {"restore", "abc"}, {"restore", "999", "--force"},
		{"restore", id, "--json"}, {"restore", id, "extra", "--force"},
	} {
		if out, err := runCLI(t, root, append([]string{"checkpoint"}, args...)...); err == nil || out != "" {
			t.Fatalf("checkpoint %v: out %q error %v", args, out, err)
		}
	}
	var restored workspace.Checkpoint
	must(t, json.Unmarshal([]byte(mustCLI(t, root, "checkpoint", "restore", id, "--force", "--json")), &restored))
	if !reflect.DeepEqual(restored, first) {
		t.Fatalf("restored unexpected checkpoint: %+v", restored)
	}
	data, err := os.ReadFile(filepath.Join(root, "work"))
	must(t, err)
	if string(data) != "one" || !reflect.DeepEqual(before, readRepoMeta(t, root)) {
		t.Fatalf("restore changed history or got wrong bytes: %q", data)
	}
	if got := mustCLI(t, root, "status", "--porcelain"); got != "A  work\n" {
		t.Fatalf("wrong status after restore: %q", got)
	}
}
