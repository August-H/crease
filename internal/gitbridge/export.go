package gitbridge

import (
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"crease/internal/model"
	"crease/internal/objectstore"
)

// ExportOptions pins an existing destination and identifies tips previously
// imported into this workspace. The source mapping is a local optimization.
type ExportOptions struct {
	Branch     string
	Previous   string
	SourceBase string
	Imported   map[string]string
}

// Export builds an undeltified pack of the translated history. Git checks the entire pack
// before a compare-and-swap publishes the branch. No index, checkout, helper
// ref or worktree is used in the receiving repository.
func Export(src objectstore.Store, head, path string, opts ExportOptions) (Result, error) {
	branch, previous, sourceBase := opts.Branch, opts.Previous, opts.SourceBase
	g, err := destination(path, branch, previous)
	if err != nil {
		return Result{}, err
	}
	file, err := os.CreateTemp("", "crease-git-*.pack")
	if err != nil {
		return Result{}, err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err = file.Write(make([]byte, 12)); err != nil {
		return Result{}, err
	}
	p := pack{repository: g, file: file, seen: map[string]bool{}}
	c := converter{put: p.add}
	c.reuse = func(id string) string {
		if previous != "" {
			if id == sourceBase {
				return previous
			}
			return ""
		}
		// A review branch sent back to its original Git repository should
		// share that exact history, including committer and signature headers.
		candidate := opts.Imported[id]
		if g.valid(candidate) {
			if _, err := g.run(nil, "cat-file", "-e", candidate+"^{commit}"); err == nil {
				return candidate
			}
		}
		return ""
	}
	c.read = func(id, kind string) (model.Object, error) {
		o, err := src.Get(id)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return o, fmt.Errorf("missing %s %s, fetch --full before exporting: %w", kind, id, err)
			}
			return o, err
		}
		if o.Type != kind {
			return o, errors.New("unexpected Crease object type")
		}
		return o, nil
	}
	result, err := c.history(head)
	if err != nil {
		return Result{}, err
	}
	result.Crease = head
	result.Git = c.known[head].id
	result.Branch = branch
	if previous != "" && !p.seen[previous] && c.known[sourceBase].id != previous {
		return Result{}, errors.New("Git export is not a fast-forward")
	}
	if result.Git == previous {
		return result, nil
	}
	if len(p.seen) > 0 {
		if err = p.publish(); err != nil {
			return Result{}, err
		}
	}
	ref := "refs/heads/" + branch
	if err = g.checkWorktrees(ref); err != nil {
		return Result{}, err
	}
	if previous == "" {
		previous = strings.Repeat("0", 2*g.size)
	}
	_, err = g.run(nil, "update-ref", "--no-deref", ref, result.Git, previous)
	return result, err
}

type pack struct {
	*repository
	file *os.File
	seen map[string]bool
	z    *zlib.Writer
}

func (p *pack) add(o model.Object) (string, error) {
	var code byte
	data := o.Data
	switch o.Type {
	case "commit":
		c, err := o.Commit()
		if err != nil {
			return "", err
		}
		data, err = gitCommit(c)
		if err != nil {
			return "", err
		}
		code = 1
	case "tree":
		t, err := o.Tree()
		if err != nil {
			return "", err
		}
		data = gitTree(t)
		code = 2
	case "blob":
		code = 3
	default:
		return "", errors.New("unsupported Git object type")
	}
	if len(data) > model.MaxObject {
		return "", errors.New("converted Git object exceeds 8 MiB")
	}
	id := p.objectID(o.Type, data)
	if p.seen[id] {
		return id, nil
	}
	p.seen[id] = true
	// Git pack v2 stores four size bits with the object type, followed by
	// seven-bit continuation groups and an independent zlib stream.
	n := len(data)
	header := []byte{code<<4 | byte(n&15)}
	for n >>= 4; n > 0; n >>= 7 {
		header[len(header)-1] |= 0x80
		header = append(header, byte(n&127))
	}
	if _, err := p.file.Write(header); err != nil {
		return "", err
	}
	if p.z == nil {
		p.z = zlib.NewWriter(p.file)
	} else {
		p.z.Reset(p.file)
	}
	if _, err := p.z.Write(data); err != nil {
		return "", err
	}
	return id, p.z.Close()
}

func (p *pack) publish() error {
	header := [12]byte{'P', 'A', 'C', 'K', 0, 0, 0, 2}
	binary.BigEndian.PutUint32(header[8:], uint32(len(p.seen)))
	if _, err := p.file.WriteAt(header[:], 0); err != nil {
		return err
	}
	if _, err := p.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := p.hash()
	if _, err := io.Copy(h, p.file); err != nil {
		return err
	}
	if _, err := p.file.Write(h.Sum(nil)); err != nil {
		return err
	}
	if _, err := p.file.Seek(0, io.SeekStart); err != nil {
		return err
	}
	_, err := p.run(p.file, "index-pack", "--stdin", "--strict")
	return err
}
