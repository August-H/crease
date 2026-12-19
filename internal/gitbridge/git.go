// Package gitbridge translates reachable committed history between a local Git
// repository and a Crease object store. Neither working tree is consulted.
package gitbridge

import (
	"bytes"
	"crypto/sha1" // Git's traditional object format.
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"crease/internal/model"
)

type Result struct {
	Branch  string `json:"branch"`
	Git     string `json:"git"`
	Crease  string `json:"crease"`
	Commits int    `json:"commits"`
	Trees   int    `json:"trees"`
	Blobs   int    `json:"blobs"`
}

type repository struct {
	dir  string
	hash func() hash.Hash
	size int
}

// Reject accidental discovery of the parent repository (particularly when
// exporting to a misspelled path inside another checkout).
func open(path string) (*repository, error) {
	g := &repository{dir: path}
	bare, err := g.run(nil, "rev-parse", "--is-bare-repository")
	if err != nil {
		return nil, err
	}
	rootFlag := "--show-toplevel"
	if bare == "true" {
		rootFlag = "--absolute-git-dir"
	}
	root, err := g.run(nil, "rev-parse", rootFlag)
	if err != nil {
		return nil, err
	}
	actual, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	want, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !os.SameFile(actual, want) {
		return nil, errors.New("provide the Git repository root")
	}
	format, err := g.run(nil, "rev-parse", "--show-object-format")
	if err != nil {
		return nil, err
	}
	switch format {
	case "sha1":
		g.hash = sha1.New
	case "sha256":
		g.hash = sha256.New
	default:
		return nil, fmt.Errorf("unsupported Git object format %q", format)
	}
	g.size = g.hash().Size()
	return g, nil
}

func (g *repository) command(args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "protocol.allow=never"}, args...)...)
	cmd.Dir = g.dir
	// A calling Git hook can have exported GIT_DIR, GIT_INDEX_FILE or object
	// store overrides. The caller's repository must never become our target.
	for _, v := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(v), "GIT_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	return cmd
}

func (g *repository) run(stdin io.Reader, args ...string) (string, error) {
	cmd := g.command(args...)
	cmd.Stdin = stdin
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if stderr.Len() > 0 {
			return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(stderr.String()))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(out), "\n"), "\r"), nil
}

func (g *repository) valid(id string) bool {
	if len(id) != 2*g.size || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func (g *repository) objectID(kind string, data []byte) string {
	h := g.hash()
	fmt.Fprintf(h, "%s %d\x00", kind, len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// Validate the lease both before doing the conversion and atomically with
// update-ref. An ordinary Git checkout may have an unborn HEAD.
func destination(path, branch, previous string) (*repository, error) {
	if !model.ValidRef(branch) {
		return nil, errors.New("invalid Git branch")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	validator := repository{}
	if _, err = validator.run(nil, "check-ref-format", "refs/heads/"+branch); err != nil {
		return nil, errors.New("invalid Git branch")
	}
	if _, err = os.Lstat(abs); os.IsNotExist(err) {
		if previous != "" {
			return nil, errors.New("expected an existing Git branch")
		}
		if err = os.Mkdir(abs, 0700); err != nil {
			return nil, err
		}
		validator.dir = abs
		if _, err = validator.run(nil, "init", "--bare", "--initial-branch="+branch); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	g, err := open(abs)
	if err != nil {
		return nil, err
	}
	if previous != "" && !g.valid(previous) {
		return nil, errors.New("--expect-previous requires a full Git commit ID")
	}
	ref := "refs/heads/" + branch
	if _, err = g.run(nil, "symbolic-ref", "-q", ref); err == nil {
		return nil, errors.New("cannot export into a symbolic Git branch")
	}
	refs, err := g.run(nil, "for-each-ref", "--format=%(refname) %(objectname)", ref)
	if err != nil {
		return nil, err
	}
	var old string
	for _, line := range strings.Split(refs, "\n") {
		if name, id, ok := strings.Cut(line, " "); ok && name == ref {
			old = id
		}
	}
	if old != previous {
		return nil, fmt.Errorf("Git destination %s has changed or already exists; supply --expect-previous with its current full ID", branch)
	}
	if err = g.checkWorktrees(ref); err != nil {
		return nil, err
	}
	return g, nil
}

func (g *repository) checkWorktrees(ref string) error {
	out, err := g.run(nil, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	for _, field := range strings.Split(out, "\x00") {
		if field == "branch "+ref {
			return errors.New("cannot export into a checked-out Git branch")
		}
	}
	return nil
}
