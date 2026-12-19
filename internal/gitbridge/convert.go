package gitbridge

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"crease/internal/model"
)

type translation struct {
	id, kind      string
	height, files int
}

type converter struct {
	// Stop at an exact pair of tips established by an earlier transfer.
	// During export this retains the original Git commit (including extra
	// headers which are not represented in a Crease commit).
	reuse  func(string) string
	read   func(id, kind string) (model.Object, error)
	put    func(model.Object) (string, error)
	known  map[string]translation
	result Result
}

// Commit chains can run very deep. The stack keeps only IDs (no messages or
// snapshots), while tree recursion is bounded by the format's nesting limit.
func (c *converter) history(head string) (Result, error) {
	c.known = make(map[string]translation)
	active := make(map[string]bool)
	stack := []string{head}
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		if c.reuse != nil && !active[id] && c.known[id].id == "" {
			if dest := c.reuse(id); dest != "" {
				c.known[id] = translation{id: dest, kind: "commit"}
			}
		}
		if v, ok := c.known[id]; ok {
			if v.kind != "commit" {
				return Result{}, errors.New("expected commit")
			}
			stack = stack[:len(stack)-1]
			continue
		}
		if len(c.known)+len(active) >= 2_000_000 {
			return Result{}, errors.New("history exceeds object limit")
		}
		obj, err := c.read(id, "commit")
		if err != nil {
			return Result{}, fmt.Errorf("commit %s: %w", id, err)
		}
		m, err := obj.Commit()
		if err != nil {
			return Result{}, err
		}
		if !active[id] {
			active[id] = true
			for _, p := range m.Parents {
				if active[p] {
					return Result{}, errors.New("cyclic commit history")
				}
				stack = append(stack, p)
			}
			if len(m.Parents) != 0 {
				continue
			}
		}
		for i, p := range m.Parents {
			m.Parents[i] = c.known[p].id
		}
		t, err := c.file(m.Tree, "tree", 0)
		if err != nil {
			return Result{}, fmt.Errorf("commit %s: %w", id, err)
		}
		m.Tree = t.id
		obj.Data, err = json.Marshal(m)
		if err != nil {
			return Result{}, err
		}
		dest, err := c.put(obj)
		if err != nil {
			return Result{}, err
		}
		c.known[id] = translation{id: dest, kind: "commit"}
		c.result.Commits++
		delete(active, id)
		stack = stack[:len(stack)-1]
	}
	return c.result, nil
}

func (c *converter) file(id, kind string, depth int) (translation, error) {
	v, ok := c.known[id]
	if depth+v.height > 100 {
		return v, errors.New("tree nesting exceeds limit")
	}
	if ok {
		if v.kind != kind {
			return v, errors.New("inconsistent file type")
		}
		return v, nil
	}
	if len(c.known) >= 2_000_000 {
		return v, errors.New("history exceeds object limit")
	}
	obj, err := c.read(id, kind)
	if err != nil {
		return v, err
	}
	v.kind = kind
	if kind == "tree" {
		t, err := obj.Tree()
		if err != nil {
			return v, err
		}
		for i, e := range t.Entries {
			child := "blob"
			d := 0
			if e.Mode == "tree" {
				child = "tree"
				d = depth + 1
			}
			next, err := c.file(e.ID, child, d)
			if err != nil {
				return v, fmt.Errorf("%q: %w", e.Name, err)
			}
			t.Entries[i].ID = next.id
			v.files += next.files
			if v.files > 1_000_000 {
				return v, errors.New("snapshot exceeds path limit")
			}
			if child == "tree" {
				v.height = max(v.height, 1+next.height)
			}
		}
		model.Sort(t.Entries)
		obj.Data, err = json.Marshal(t)
		if err != nil {
			return v, err
		}
		c.result.Trees++
	} else {
		c.result.Blobs++
		v.files = 1
	}
	v.id, err = c.put(obj)
	if err == nil {
		c.known[id] = v
	}
	return v, err
}

// The intermediate form has source IDs until all its children are translated.
// Canonical model validation happens immediately after ID substitution.
func (g *repository) parseTree(data []byte) (model.Tree, error) {
	t := model.Tree{Entries: []model.Entry{}}
	for len(data) > 0 {
		record, rest, ok := bytes.Cut(data, []byte{0})
		mode, name, sep := strings.Cut(string(record), " ")
		if !ok || !sep || len(rest) < g.size || strings.Contains(name, "/") || !model.ValidPath(name) {
			return t, fmt.Errorf("invalid Git tree entry %q", name)
		}
		en := model.Entry{Name: name, ID: hex.EncodeToString(rest[:g.size])}
		switch mode {
		case "40000":
			en.Mode = "tree"
		case "100644":
			en.Mode = "file"
		case "100755":
			en.Mode = "exec"
		default:
			return t, fmt.Errorf("unsupported Git mode %q at %q (symlinks and submodules cannot be imported)", mode, name)
		}
		t.Entries = append(t.Entries, en)
		data = rest[g.size:]
	}
	return t, nil
}

func gitTree(t model.Tree) []byte {
	// Git sorts a directory as if its name ended in a slash.
	key := func(e model.Entry) string {
		if e.Mode == "tree" {
			return e.Name + "/"
		}
		return e.Name
	}
	slices.SortFunc(t.Entries, func(a, b model.Entry) int { return strings.Compare(key(a), key(b)) })
	var out bytes.Buffer
	for _, en := range t.Entries {
		mode := "100644"
		switch en.Mode {
		case "tree":
			mode = "40000"
		case "exec":
			mode = "100755"
		}
		fmt.Fprintf(&out, "%s %s\x00", mode, en.Name)
		id, _ := hex.DecodeString(en.ID)
		out.Write(id)
	}
	return out.Bytes()
}

func (g *repository) parseCommit(data []byte) (model.Commit, error) {
	m := model.Commit{Parents: []string{}}
	headers, message, ok := bytes.Cut(data, []byte("\n\n"))
	if !ok || !utf8.Valid(message) || len(message) == 0 || bytes.IndexByte(message, 0) >= 0 {
		return m, errors.New("expected a nonempty UTF-8 Git commit message without NUL bytes")
	}
	m.Message = string(message)
	var extra string
	for line := range strings.SplitSeq(string(headers), "\n") {
		k, v, _ := strings.Cut(line, " ")
		switch k {
		case "tree":
			if !g.valid(v) || m.Tree != "" {
				return m, errors.New("invalid Git commit tree")
			}
			m.Tree = v
		case "parent":
			if !g.valid(v) || len(m.Parents) >= 2 {
				return m, errors.New("invalid Git parent or unsupported octopus merge")
			}
			m.Parents = append(m.Parents, v)
		case "author":
			i := strings.LastIndex(v, "> ")
			if i < 0 || !utf8.ValidString(v) || m.Author != "" {
				return m, errors.New("invalid Git author")
			}
			m.Author = v[:i+1]
			raw, zone, ok := strings.Cut(v[i+2:], " ")
			seconds, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || !ok || len(zone) != 5 || seconds < 0 || seconds > 253402300799 {
				return m, errors.New("invalid Git author timestamp")
			}
			m.Time = time.Unix(seconds, 0).UTC().Format(time.RFC3339Nano)
		case "crease-origin":
			extra = v
		}
	}
	if m.Tree == "" || m.Author == "" {
		return m, errors.New("incomplete Git commit")
	}
	// Restore subsecond precision and authors without email only when the
	// extension agrees with the public Git identity and timestamp.
	if stamp, encoded, ok := strings.Cut(extra, " "); ok {
		author, err := base64.RawStdEncoding.DecodeString(encoded)
		date, e := time.Parse(time.RFC3339Nano, stamp)
		if err == nil && e == nil && utf8.Valid(author) && len(author) > 0 && gitIdentity(string(author)) == m.Author && date.UTC().Truncate(time.Second).Format(time.RFC3339) == m.Time {
			m.Author, m.Time = string(author), stamp
		}
	}
	return m, nil
}

func gitIdentity(author string) string {
	if i := strings.LastIndex(author, " <"); i > 0 && strings.HasSuffix(author, ">") && strings.Count(author, "<") == 1 && strings.Count(author, ">") == 1 {
		return author
	}
	return strings.NewReplacer("<", "(", ">", ")").Replace(author) + " <crease@localhost>"
}

func gitCommit(c model.Commit) ([]byte, error) {
	date, err := time.Parse(time.RFC3339Nano, c.Time)
	if err != nil || date.Unix() < 0 || strings.ContainsAny(c.Author, "\r\n\x00") || strings.ContainsRune(c.Message, 0) {
		return nil, errors.New("unsupported commit timestamp, author or message")
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "tree %s\n", c.Tree)
	for _, id := range c.Parents {
		fmt.Fprintf(&out, "parent %s\n", id)
	}
	author := gitIdentity(c.Author)
	fmt.Fprintf(&out, "author %s %d +0000\ncommitter %s %d +0000\n", author, date.Unix(), author, date.Unix())
	if c.Author != author || date.UTC().Format(time.RFC3339) != c.Time {
		fmt.Fprintf(&out, "crease-origin %s %s\n", c.Time, base64.RawStdEncoding.EncodeToString([]byte(c.Author)))
	}
	out.WriteByte('\n')
	out.WriteString(c.Message)
	return out.Bytes(), nil
}
