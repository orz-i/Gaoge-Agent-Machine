// Package connectstate retains private local discovery information for gam connect.
package connectstate

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

const (
	TokenFile       = "local-management-token"
	ManagementFile  = "management.json"
	runtimeLockFile = "management.lock"
)

// ValidateLocalAddress accepts only literal loopback IP addresses and numeric
// ports, including zero. No name resolution or interface zones are allowed.
func ValidateLocalAddress(address string) error {
	addr, err := netip.ParseAddrPort(address)
	if err != nil || addr.Addr().Zone() != "" || !addr.Addr().Unmap().IsLoopback() {
		return errors.New("requires a literal loopback IP address and numeric port (0-65535)")
	}
	return nil
}

// LoadToken verifies the credential's privacy before returning its contents.
func LoadToken(dir string) (string, error) {
	data, err := platform.ReadPrivateFile(filepath.Join(dir, TokenFile))
	if err != nil {
		return "", err
	}
	token := strings.TrimSuffix(string(data), "\n")
	decoded, err := hex.DecodeString(token)
	if err != nil || len(decoded) != 32 {
		return "", errors.New("invalid local management credential")
	}
	return token, nil
}

// TokenForStart loads an existing credential or generates an unpublished one.
// Start publishes it only after server configuration has been validated.
func TokenForStart(dir string) (string, error) {
	token, err := LoadToken(dir)
	if !errors.Is(err, os.ErrNotExist) {
		return token, err
	}
	var value [32]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

// PersistToken publishes the local credential after the caller has validated
// the service configuration. It is used by daemon installation as well as a
// foreground runtime restart.
func PersistToken(dir, token string) error {
	if err := platform.MkdirAllPrivate(dir); err != nil {
		return err
	}
	if err := platform.CheckPrivateDir(dir); err != nil {
		return fmt.Errorf("connect state directory must be private: %w", err)
	}
	return retainToken(dir, token)
}

// Runtime serializes status updates and fences concurrent users of one state
// directory with an OS-held lock. A crash releases the lock automatically.
type Runtime struct {
	mu     sync.Mutex
	dir    string
	lock   *os.File
	status v1.ConnectStatus
}

func New(dir string) *Runtime { return &Runtime{dir: dir} }

// Start retains the local credential and replaces only a current runtime snapshot.
// The caller must Close after all status writers and HTTP handlers have stopped.
func (r *Runtime) Start(token string) (err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lock != nil {
		return errors.New("connect runtime already started")
	}
	if err := platform.MkdirAllPrivate(r.dir); err != nil {
		return fmt.Errorf("create connect state directory: %w", err)
	}
	if err := platform.CheckPrivateDir(r.dir); err != nil {
		return fmt.Errorf("connect state directory must be private: %w", err)
	}
	lock, err := lockRuntime(filepath.Join(r.dir, runtimeLockFile))
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, lock.Close())
		}
	}()
	if _, err := LoadRuntime(r.dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("refusing to overwrite incompatible runtime metadata: %w", err)
	}
	if err := retainToken(r.dir, token); err != nil {
		return err
	}
	now := time.Now().UTC()
	r.status = v1.ConnectStatus{
		OperationRevision: v1.OperationWireRevision, Version: 1, InstanceID: rand.Text(), PID: os.Getpid(), ProcessRunning: true,
		TunnelState: v1.TunnelStopped, StartedAt: now, UpdatedAt: now,
	}
	if err := r.save(); err != nil {
		return err
	}
	r.lock = lock
	return nil
}

func retainToken(dir, token string) (err error) {
	decoded, err := hex.DecodeString(token)
	if err != nil || len(decoded) != 32 {
		return errors.New("invalid local management credential")
	}
	path := filepath.Join(dir, TokenFile)
	f, err := platform.CreatePrivateFile(path)
	if err == nil {
		defer func() {
			if closeErr := f.Close(); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
			if err != nil {
				_ = os.Remove(path) //nolint:errcheck // Best-effort cleanup of a failed private-file creation.
			}
		}()
		if _, err = f.WriteString(token + "\n"); err == nil {
			err = f.Sync()
		}
		return err
	}
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	saved, err := LoadToken(dir)
	if err != nil {
		return err
	}
	if saved != token {
		return errors.New("local management credential changed during startup; retry connect")
	}
	return nil
}

func (r *Runtime) Snapshot() v1.ConnectStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *Runtime) SetLocalAPI(address string) error {
	if err := ValidateLocalAddress(address); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.LocalAPI = v1.LocalAPIStatus{Listening: true, Address: address}
	return r.save()
}

func (r *Runtime) SetTunnelState(state v1.TunnelState) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status.TunnelState = state
	return r.save()
}

// Close publishes stopped facts before releasing ownership. The last address is
// retained for diagnostics, with listening=false. The credential survives restart.
func (r *Runtime) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lock == nil {
		return nil
	}
	r.status.ProcessRunning = false
	r.status.LocalAPI.Listening = false
	r.status.TunnelState = v1.TunnelStopped
	err := errors.Join(r.save(), r.lock.Close())
	r.lock = nil
	return err
}

// save is called with mu held; snapshots never contain any credentials.
func (r *Runtime) save() error {
	r.status.UpdatedAt = time.Now().UTC()
	data, err := json.Marshal(r.status)
	if err != nil {
		return err
	}
	return platform.WritePrivateFile(filepath.Join(r.dir, ManagementFile), append(data, '\n'))
}

func LoadRuntime(dir string) (v1.ConnectStatus, error) {
	var status v1.ConnectStatus
	data, err := platform.ReadPrivateFile(filepath.Join(dir, ManagementFile))
	if err != nil {
		return status, err
	}
	if err := json.Unmarshal(data, &status); err != nil {
		return v1.ConnectStatus{}, err
	}
	if status.Version != 1 || status.InstanceID == "" || status.PID <= 0 {
		return v1.ConnectStatus{}, errors.New("invalid connect runtime metadata")
	}
	return status, nil
}
