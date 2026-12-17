package desktopauth

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

const maxPolicyBytes = 1 << 20

const ControlDomainDesktop = "gam.desktop.control.v1"

// Source pins the directory. The operator can atomically replace the policy
// at this path. No successful decision is cached.
type Source struct {
	path        string
	resolvedDir string
	parent      os.FileInfo
	compat      bool
}

// Open validates configuration before any desktop backend is queried. Only an
// intentionally omitted path selects the pre-negotiation compatibility rules.
func Open(path, workspace string) (Source, error) {
	if path == "" {
		return Source{compat: true}, nil
	}
	s, err := newPrivateSource(path, workspace)
	if err != nil {
		return Source{}, err
	}
	if _, err := s.Read(false); err != nil {
		return Source{}, err
	}
	return s, nil
}

// OpenPrivateFile opens a required policy file after pinning its parent
// directory and checking that it is outside the workspace. The caller owns
// the document format; this helper only performs the hardened file checks.
func OpenPrivateFile(path, workspace string) (Source, error) {
	if path == "" {
		return Source{}, errors.New("private policy path is required")
	}
	s, err := newPrivateSource(path, workspace)
	if err != nil {
		return Source{}, err
	}
	if _, err := s.readPrivate(); err != nil {
		return Source{}, err
	}
	return s, nil
}

func newPrivateSource(path, workspace string) (Source, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return Source{}, err
	}
	dir := filepath.Dir(absolute)
	parent, err := os.Stat(dir)
	if err != nil {
		return Source{}, err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return Source{}, err
	}
	if err := checkLocation(dir, resolved, 0, workspace); err != nil {
		return Source{}, err
	}
	return Source{path: absolute, resolvedDir: resolved, parent: parent}, nil
}

// CheckLocation also applies to daemon files that select a desktop policy.
// The service manager can check the location before creating its directories.
func CheckLocation(path, workspace string) error {
	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return err
	}
	resolved, missing, err := platform.ResolveStateDir(dir)
	if err != nil {
		return err
	}
	return checkLocation(dir, resolved, missing, workspace)
}

func checkLocation(dir, resolved string, missing int, workspace string) error {
	if workspace == "" {
		return nil
	}
	root, err := filepath.Abs(workspace)
	if err != nil {
		return err
	}
	ws, err := os.Stat(root)
	if err != nil {
		return err
	}
	// Check both the configured path and its destination. SameFile also
	// catches alternate names on case-insensitive filesystems.
	for _, start := range []string{dir, resolved} {
		inside, err := platform.PathInsideDir(root, start)
		if err != nil {
			return err
		}
		if inside {
			return errInWorkspace
		}
		for range missing {
			start = filepath.Dir(start)
		}
		if err := checkAncestors(ws, start); err != nil {
			return err
		}
	}
	return nil
}

func checkAncestors(workspace os.FileInfo, start string) error {
	for p := start; ; p = filepath.Dir(p) {
		info, err := os.Stat(p)
		if err != nil {
			return err
		}
		if os.SameFile(workspace, info) {
			return errInWorkspace
		}
		if p == filepath.Dir(p) {
			return nil
		}
	}
}

var errInWorkspace = errors.New("desktop policy must be outside the workspace")

// Read rechecks privacy, identity and the entire document. A read failure
// returns a deny-all policy and an error. Callers must stop affected sessions.
func (s Source) Read(allowHost bool) (Policy, error) {
	if s.compat {
		return Policy{source: s, allowHost: allowHost}, nil
	}
	data, err := s.readPrivate()
	if err != nil {
		return Policy{}, fmt.Errorf("read desktop policy: %w", err)
	}
	p, err := decodePolicy(data, allowHost)
	if err != nil {
		return Policy{}, fmt.Errorf("invalid desktop policy: %w", err)
	}
	p.source = s
	return p, nil
}

// ReadRaw returns the pinned file bytes without interpreting the document.
// Mobile authorization uses this to decode its own policy schema while sharing
// the desktop package's file identity and privacy checks.
func (s Source) ReadRaw() ([]byte, error) {
	return s.readPrivate()
}

func (s Source) readPrivate() (data []byte, err error) {
	if s.parent == nil {
		return nil, errors.New("desktop policy is not configured")
	}
	dir := filepath.Dir(s.path)
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	if resolved != s.resolvedDir {
		return nil, errors.New("desktop policy directory changed")
	}
	if err := platform.CheckPrivateDir(dir); err != nil {
		return nil, fmt.Errorf("private directory required: %w", err)
	}
	f, err := openPolicyFile(s.path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if err := platform.CheckPrivateFile(f); err != nil {
		return nil, fmt.Errorf("private file required: %w", err)
	}
	data, err = io.ReadAll(io.LimitReader(f, maxPolicyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxPolicyBytes {
		return nil, errors.New("desktop policy exceeds 1 MiB")
	}
	return data, s.checkIdentity(f)
}

var errLinked = errors.New("desktop policy must be a single file without other links")

func (s Source) checkIdentity(f *os.File) error {
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	current, err := os.Lstat(s.path)
	if err != nil {
		return err
	}
	parent, err := os.Stat(filepath.Dir(s.path))
	if err != nil {
		return err
	}
	if !os.SameFile(opened, current) || !os.SameFile(parent, s.parent) {
		return errors.New("desktop policy path changed during read")
	}
	return checkPolicyIdentity(f, opened, parent)
}
