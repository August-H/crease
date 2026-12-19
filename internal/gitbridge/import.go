package gitbridge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"crease/internal/model"
	"crease/internal/objectstore"
)

// Import uses one batch reader for the entire graph, including binary blobs.
// Pin the source once and request every object by full ID. A shallow clone
// with missing parents must fail rather than silently truncating history.
func Import(dst objectstore.Store, path, ref, previous, sourceBase string) (Result, error) {
	g, err := open(path)
	if err != nil {
		return Result{}, err
	}
	head, err := g.run(nil, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return Result{}, err
	}
	if !g.valid(head) {
		return Result{}, errors.New("expected a single Git commit")
	}
	cmd := g.command("cat-file", "--batch")
	in, err := cmd.StdinPipe()
	if err != nil {
		return Result{}, err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, err
	}
	defer out.Close()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		return Result{}, err
	}
	reader := bufio.NewReader(out)
	c := converter{put: dst.Put}
	if g.valid(sourceBase) && model.ValidID(previous) && dst.Exists(previous) {
		c.reuse = func(id string) string {
			if id == sourceBase {
				return previous
			}
			return ""
		}
	}
	c.read = func(id, kind string) (model.Object, error) {
		o := model.Object{Type: kind}
		if _, err := io.WriteString(in, id+"\n"); err != nil {
			return o, err
		}
		line, err := reader.ReadString('\n')
		if err != nil {
			return o, err
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != id || fields[1] != kind {
			return o, fmt.Errorf("missing or unexpected Git %s %s; provide a complete local clone", kind, id)
		}
		n, err := strconv.Atoi(fields[2])
		if err != nil || n < 0 || n > model.MaxObject {
			return o, fmt.Errorf("Git %s exceeds the 8 MiB object limit", kind)
		}
		raw := make([]byte, n+1)
		if _, err = io.ReadFull(reader, raw); err != nil {
			return o, err
		}
		if raw[n] != '\n' || g.objectID(kind, raw[:n]) != id {
			return o, errors.New("invalid Git object payload")
		}
		o.Data = raw[:n]
		switch kind {
		case "commit":
			m, err := g.parseCommit(o.Data)
			if err != nil {
				return o, err
			}
			o.Data, err = json.Marshal(m)
			return o, err
		case "tree":
			t, err := g.parseTree(o.Data)
			if err != nil {
				return o, err
			}
			o.Data, err = json.Marshal(t)
			return o, err
		}
		return o, nil
	}
	result, err := c.history(head)
	in.Close()
	if err != nil {
		// An oversized object can still be filling stdout. Interrupt the
		// reader before Wait rather than waiting for the entire payload.
		out.Close()
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if err != nil {
		return Result{}, err
	}
	if waitErr != nil {
		return Result{}, fmt.Errorf("git cat-file: %w: %s", waitErr, stderr.String())
	}
	result.Git = head
	result.Crease = c.known[head].id
	return result, dst.Flush()
}
