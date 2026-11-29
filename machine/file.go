package machine

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
)

const MaxUploadBytes int64 = 64 << 20

var (
	ErrInvalidPath = errors.New("path must be relative to the workspace")
	ErrUploadLimit = errors.New("upload exceeds size limit")
)

type Entry struct {
	Name      string `json:"name"`
	Directory bool   `json:"directory"`
	Mode      string `json:"mode"`
	Size      int64  `json:"size"`
}

func localPath(name string) (string, error) {
	if !filepath.IsLocal(name) {
		return "", ErrInvalidPath
	}
	return filepath.Clean(name), nil
}

func (m *Local) List(name string) ([]Entry, error) {
	name, err := localPath(name)
	if err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.info.State != Running {
		return nil, ErrClosed
	}
	f, err := m.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(entries))
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		out = append(out, Entry{Name: e.Name(), Directory: e.IsDir(), Mode: info.Mode().String(), Size: info.Size()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *Local) MkdirAll(name string) error {
	name, err := localPath(name)
	if err != nil {
		return err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.info.State != Running {
		return ErrClosed
	}
	return m.root.MkdirAll(name, 0700)
}

// Download copies a regular workspace file to the caller's writer.
func (m *Local) Download(name string, dst io.Writer) (int64, error) {
	name, err := localPath(name)
	if err != nil {
		return 0, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.info.State != Running {
		return 0, ErrClosed
	}
	info, err := m.root.Stat(name)
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("download requires a regular file")
	}
	f, err := m.root.Open(name)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return io.Copy(dst, f)
}

// Upload atomically replaces a workspace file after a bounded streaming write.
// The parent directory must already exist. Failed uploads leave the old file
// untouched. New files are private to the executing OS user.
func (m *Local) Upload(name string, src io.Reader) (int64, error) {
	name, err := localPath(name)
	if err != nil {
		return 0, err
	}
	if name == "." {
		return 0, errors.New("cannot replace workspace root")
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.info.State != Running {
		return 0, ErrClosed
	}
	var token [16]byte
	rand.Read(token[:])
	tmp := filepath.Join(filepath.Dir(name), ".gam-upload-"+hex.EncodeToString(token[:]))
	f, err := m.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return 0, err
	}
	defer m.root.Remove(tmp)
	n, copyErr := io.Copy(f, io.LimitReader(src, MaxUploadBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		return n, copyErr
	}
	if n > MaxUploadBytes {
		return n, ErrUploadLimit
	}
	if closeErr != nil {
		return n, closeErr
	}
	if err := m.root.Rename(tmp, name); err != nil {
		return n, fmt.Errorf("publish upload: %w", err)
	}
	return n, nil
}

func (m *Local) Remove(name string) error {
	name, err := localPath(name)
	if err != nil {
		return err
	}
	if name == "." {
		return errors.New("cannot remove workspace root")
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.info.State != Running {
		return ErrClosed
	}
	return m.root.Remove(name)
}
