package machine

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const (
	MaxUploadBytes        int64 = 256 << 20
	MaxUploadCeilingBytes int64 = 512 << 20
)

var (
	ErrInvalidPath = errors.New("path must be relative to the workspace")
	ErrUploadLimit = errors.New("upload exceeds size limit")
)

type Entry = v1.Entry

// UploadOptions extends atomic uploads with an optional content precondition.
// MaxBytes uses the same limits and zero default as UploadWithLimit.
type UploadOptions struct {
	MaxBytes      int64
	IfMatchSHA256 string
}

func localPath(name string) (string, error) {
	if !filepath.IsLocal(name) {
		return "", ErrInvalidPath
	}
	return filepath.Clean(name), nil
}

func (m *Local) List(name string) (out []Entry, err error) {
	name, err = localPath(name)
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
	defer func() { err = errors.Join(err, f.Close()) }()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	out = make([]Entry, 0, len(entries))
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
	return m.root.MkdirAll(name, 0o700)
}

// streamRoot pins the workspace without holding the lifecycle lock while a
// caller-provided stream is blocked. The stream owns its root until return.
func (m *Local) streamRoot() (*os.Root, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.info.State != Running {
		return nil, ErrClosed
	}
	return m.root.OpenRoot(".")
}

type machineReader struct {
	m *Local
	r io.Reader
}

func (r machineReader) Read(p []byte) (int, error) {
	if r.m.ctx.Err() != nil {
		return 0, ErrClosed
	}
	return r.r.Read(p)
}

// Download copies a regular workspace file to the caller's writer. Close
// stops new reads but cannot interrupt an arbitrary caller's blocked Write.
func (m *Local) Download(name string, dst io.Writer) (n int64, err error) {
	name, err = localPath(name)
	if err != nil {
		return 0, err
	}
	root, err := m.streamRoot()
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	info, err := root.Stat(name)
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("download requires a regular file")
	}
	f, err := root.Open(name)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if info, err := f.Stat(); err != nil {
		return 0, err
	} else if !info.Mode().IsRegular() {
		return 0, errors.New("download requires a regular file")
	}
	return io.Copy(dst, machineReader{m: m, r: f})
}

// Upload atomically replaces a workspace file after a bounded streaming write.
// The parent directory must already exist. Failed uploads leave the old file
// untouched. New files are private to the executing OS user.
func (m *Local) Upload(name string, src io.Reader) (n int64, err error) {
	return m.UploadWithLimit(name, src, MaxUploadBytes)
}

func uploadLimit(limit int64) (int64, error) {
	if limit < 0 || limit > MaxUploadCeilingBytes {
		return 0, fmt.Errorf("max upload bytes must be between 1 and %d (0 uses the default)", MaxUploadCeilingBytes)
	}
	if limit == 0 {
		limit = MaxUploadBytes
	}
	return limit, nil
}

// UploadWithLimit applies a per-upload limit without changing Upload's default.
// Zero selects MaxUploadBytes; positive limits cannot exceed MaxUploadCeilingBytes.
func (m *Local) UploadWithLimit(name string, src io.Reader, limit int64) (n int64, err error) {
	n, _, err = m.UploadWithOptions(name, src, UploadOptions{MaxBytes: limit})
	return n, err
}

// UploadWithOptions returns the published content's SHA-256. A supplied hash
// must match an existing file immediately before publication; conflicts leave
// it untouched. The check and rename are serialized with uploads and patches.
func (m *Local) UploadWithOptions(name string, src io.Reader, opts UploadOptions) (n int64, sha256Hex string, err error) {
	ifMatch, err := normalizeSHA256Hex(opts.IfMatchSHA256)
	if err != nil {
		return 0, "", err
	}
	limit, err := uploadLimit(opts.MaxBytes)
	if err != nil {
		return 0, "", err
	}
	name, err = localPath(name)
	if err != nil {
		return 0, "", err
	}
	if name == "." {
		return 0, "", errors.New("cannot replace workspace root")
	}
	root, err := m.streamRoot()
	if err != nil {
		return 0, "", err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	var token [16]byte
	rand.Read(token[:])
	tmp := filepath.Join(filepath.Dir(name), ".gam-upload-"+hex.EncodeToString(token[:]))
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if ifMatch != "" && errors.Is(err, os.ErrNotExist) {
			return 0, "", &codingFileError{ErrConflict, "file modified since last read (sha256 mismatch)"}
		}
		return 0, "", err
	}
	defer func() {
		if cleanupErr := root.Remove(tmp); !errors.Is(cleanupErr, os.ErrNotExist) {
			err = errors.Join(err, cleanupErr)
		}
	}()
	digest := sha256.New()
	n, err = io.Copy(io.MultiWriter(f, digest), io.LimitReader(machineReader{m: m, r: src}, limit+1))
	if n > limit {
		err = errors.Join(err, ErrUploadLimit)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return n, "", err
	}
	if err = m.publishUpload(root, tmp, name, ifMatch); err != nil {
		return n, "", err
	}
	return n, hex.EncodeToString(digest.Sum(nil)), nil
}

func (m *Local) publishUpload(root *os.Root, tmp, name, ifMatch string) error {
	m.patchMu.Lock()
	defer m.patchMu.Unlock()
	if ifMatch != "" {
		if err := m.checkUploadSHA256(root, name, ifMatch); err != nil {
			return err
		}
	}
	// The final publication is serialized with Close, so a blocked upload
	// cannot publish a new file after the machine has closed.
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.info.State != Running {
		return ErrClosed
	}
	if err := root.Rename(tmp, name); err != nil {
		return fmt.Errorf("publish upload: %w", err)
	}
	return nil
}

func (m *Local) checkUploadSHA256(root *os.Root, name, ifMatch string) (err error) {
	conflict := &codingFileError{ErrConflict, "file modified since last read (sha256 mismatch)"}
	info, err := root.Stat(name)
	if errors.Is(err, os.ErrNotExist) {
		return conflict
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return conflict
	}
	f, err := root.Open(name)
	if errors.Is(err, os.ErrNotExist) {
		return conflict
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err = f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return conflict
	}
	digest := sha256.New()
	if _, err = io.Copy(digest, machineReader{m: m, r: f}); err != nil {
		return err
	}
	return checkSHA256Match(digest.Sum(nil), ifMatch)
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
