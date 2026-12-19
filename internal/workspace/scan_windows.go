//go:build windows

package workspace

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"crease/internal/model"
	"crease/internal/objectstore"
	"golang.org/x/sys/windows"
)

type fileScan struct {
	w      *Workspace
	dirs   map[string]os.FileInfo
	cutoff time.Time
}

type fileBasicInfo struct {
	CreationTime   int64
	LastAccessTime int64
	LastWriteTime  int64
	ChangeTime     int64
	FileAttributes uint32
	_              uint32
}

func (w *Workspace) newScan() (*fileScan, error) {
	st, e := os.Lstat(w.Root)
	if e != nil {
		return nil, e
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("workspace root is not a directory")
	}
	return &fileScan{w: w, dirs: map[string]os.FileInfo{"": st}, cutoff: time.Now().Add(-time.Second)}, nil
}

func (s *fileScan) close() {}

func (s *fileScan) check() error {
	for p, held := range s.dirs {
		full := s.w.Root
		if p != "" {
			full = filepath.Join(s.w.Root, filepath.FromSlash(p))
		}
		current, e := os.Lstat(full)
		if e != nil {
			return e
		}
		if !current.IsDir() || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(held, current) {
			return fmt.Errorf("directory changed during scan; retry: %s", p)
		}
	}
	return nil
}

func (s *fileScan) directory(p string) (string, error) {
	if _, ok := s.dirs[p]; ok {
		if p == "" {
			return s.w.Root, nil
		}
		return filepath.Join(s.w.Root, filepath.FromSlash(p)), nil
	}
	parent, name := path.Split(p)
	parentFull, e := s.directory(strings.TrimSuffix(parent, "/"))
	if e != nil {
		return "", e
	}
	full := filepath.Join(parentFull, name)
	st, e := os.Lstat(full)
	if e != nil {
		return "", &os.PathError{Op: "open directory without following symlinks", Path: p, Err: e}
	}
	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return "", &os.PathError{Op: "open directory without following symlinks", Path: p, Err: errors.New("not a directory")}
	}
	s.dirs[p] = st
	return full, nil
}

func (s *fileScan) stat(p string) (string, os.FileInfo, error) {
	if !model.ValidPath(p) {
		return "", nil, fmt.Errorf("unsafe path %q", p)
	}
	dir, name := path.Split(p)
	dir = strings.TrimSuffix(dir, "/")
	dirFull, e := s.directory(dir)
	if e != nil {
		return "", nil, e
	}
	full := filepath.Join(dirFull, name)
	st, e := os.Lstat(full)
	if e == nil && !st.Mode().IsRegular() {
		e = errors.New("symlinks and special files are unsupported")
	}
	if e == nil && st.Size() > model.MaxObject {
		e = errors.New("file exceeds 8 MiB limit")
	}
	return full, st, e
}

func windowsHandleStamp(h windows.Handle, st os.FileInfo) (string, time.Time, time.Time) {
	mt := st.ModTime()
	ct := mt
	var byHandle windows.ByHandleFileInformation
	vol, hi, lo := uint32(0), uint32(0), uint32(0)
	if windows.GetFileInformationByHandle(h, &byHandle) == nil {
		vol = byHandle.VolumeSerialNumber
		hi = byHandle.FileIndexHigh
		lo = byHandle.FileIndexLow
	}
	var basic fileBasicInfo
	if windows.GetFileInformationByHandleEx(h, windows.FileBasicInfo, (*byte)(unsafe.Pointer(&basic)), uint32(unsafe.Sizeof(basic))) == nil && basic.ChangeTime > 0 {
		ft := windows.Filetime{
			LowDateTime:  uint32(basic.ChangeTime),
			HighDateTime: uint32(basic.ChangeTime >> 32),
		}
		ct = time.Unix(0, ft.Nanoseconds())
	}
	return fmt.Sprintf("%x:%x:%x:%d:%d:%d:%x", vol, hi, lo, st.Size(), mt.UnixNano(), ct.UnixNano(), st.Mode()), mt, ct
}

func windowsPathStamp(full string, st os.FileInfo) (string, time.Time, time.Time) {
	f, err := os.Open(full)
	if err != nil {
		mt := st.ModTime()
		return fmt.Sprintf("0:0:0:%d:%d:%d:%x", st.Size(), mt.UnixNano(), mt.UnixNano(), st.Mode()), mt, mt
	}
	defer f.Close()
	return windowsHandleStamp(windows.Handle(f.Fd()), st)
}

func (s *fileScan) bytes(p string) ([]byte, string, error) {
	full, before, e := s.stat(p)
	if e != nil {
		return nil, "", e
	}
	a, _, _ := windowsPathStamp(full, before)
	f, e := os.Open(full)
	if e != nil {
		return nil, a, e
	}
	defer f.Close()
	opened, e := f.Stat()
	if e != nil {
		return nil, a, e
	}
	b, _, _ := windowsHandleStamp(windows.Handle(f.Fd()), opened)
	if !os.SameFile(before, opened) || a != b {
		return nil, a, fmt.Errorf("file changed while reading; retry: %s", p)
	}
	data, e := io.ReadAll(io.LimitReader(f, model.MaxObject+1))
	if e != nil {
		return nil, a, e
	}
	_, after, e := s.stat(p)
	if e != nil {
		return nil, a, e
	}
	b, _, _ = windowsPathStamp(full, after)
	if !os.SameFile(before, after) || a != b || len(data) > model.MaxObject {
		return nil, a, fmt.Errorf("file changed while reading; retry: %s", p)
	}
	return data, a, nil
}

func (s *fileScan) read(p string, persist bool) (objectstore.File, error) {
	w := s.w
	if e := w.loadIndex(); e != nil {
		return objectstore.File{}, e
	}
	full, st, e := s.stat(p)
	if e != nil {
		return objectstore.File{}, e
	}
	stamp, mtime, ctime := windowsPathStamp(full, st)
	old, ok := w.cache[p]
	file := objectstore.File{ID: old.id, Mode: old.mode}
	if ok && !old.deleted && old.stamp == stamp && mtime.Before(s.cutoff) && ctime.Before(s.cutoff) && (!persist || file == w.base[p] || w.Store.Exists(old.id)) {
		return objectstore.File{ID: old.id, Mode: old.mode}, nil
	}
	data, stamp, e := s.bytes(p)
	if e != nil {
		return objectstore.File{}, e
	}
	o := model.Object{Type: "blob", Data: data}
	id := o.ID()
	if persist {
		base := old.id
		if f, ok := w.base[p]; ok {
			base = f.ID
		}
		if _, e = w.Store.PutWithBase(o, base); e != nil {
			return objectstore.File{}, e
		}
	}
	// NTFS has no POSIX executable bit; preserve recorded "exec" mode for
	// existing tracked files so checked-out executable files stay clean.
	mode := "file"
	if f, ok := w.base[p]; ok && f.Mode == "exec" {
		mode = "exec"
	} else if ok && old.mode == "exec" {
		mode = "exec"
	}
	c := cacheEntry{stamp: stamp, id: id, mode: mode}
	if old != c {
		w.cache[p] = c
		w.indexDirty = true
	}
	return objectstore.File{ID: id, Mode: mode}, nil
}

// WorkingBytes reads only a changed diff input and checks that it still has the
// identity discovered by the inspection pass. No repository object is written.
func (w *Workspace) WorkingBytes(p string, expected objectstore.File) ([]byte, error) {
	s, e := w.newScan()
	if e != nil {
		return nil, e
	}
	defer s.close()
	b, _, e := s.bytes(p)
	if e == nil {
		e = s.check()
	}
	if e == nil && (model.Object{Type: "blob", Data: b}).ID() != expected.ID {
		e = fmt.Errorf("file changed during diff; retry: %s", p)
	}
	return b, e
}
