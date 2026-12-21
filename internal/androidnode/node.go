package androidnode

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/mobileauth"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

const defaultPolicyContent = "{\"version\":1,\"devices\":[]}\n"

func EnsureDataDir(dataDir string) error {
	if err := validateDataDir(dataDir); err != nil {
		return err
	}
	return platform.MkdirAllPrivate(dataDir)
}

func PolicyPath(dataDir string) string {
	return filepath.Join(dataDir, PolicyFileName)
}

func CredentialsPath(dataDir string) string {
	return filepath.Join(dataDir, CredentialsFileName)
}

func EnsureDefaultPolicy(dataDir string) (string, error) {
	if err := EnsureDataDir(dataDir); err != nil {
		return "", err
	}
	path := PolicyPath(dataDir)
	_, err := os.Stat(path)
	if err == nil {
		return path, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := platform.WritePrivateFile(path, []byte(defaultPolicyContent)); err != nil {
		return "", err
	}
	return path, nil
}

func ReadPolicy(dataDir string) (string, error) {
	path, err := EnsureDefaultPolicy(dataDir)
	if err != nil {
		return "", err
	}
	data, err := platform.ReadPrivateFile(path)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func SavePolicy(dataDir, rawJSON string) (grants int, err error) {
	if err = EnsureDataDir(dataDir); err != nil {
		return 0, err
	}
	tmpPath := filepath.Join(dataDir, PolicyFileName+".tmp")
	rawBytes := []byte(rawJSON)
	if err = platform.WritePrivateFile(tmpPath, rawBytes); err != nil {
		return 0, err
	}
	defer func() {
		if removeErr := os.Remove(tmpPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}()
	if _, err = mobileauth.Open(tmpPath, ""); err != nil {
		return 0, err
	}
	var doc struct {
		Devices []json.RawMessage `json:"devices"`
	}
	if err = json.Unmarshal(rawBytes, &doc); err != nil {
		return 0, err
	}
	if err = platform.WritePrivateFile(PolicyPath(dataDir), rawBytes); err != nil {
		return 0, err
	}
	return len(doc.Devices), nil
}

func PolicyTemplate(id Identity) (string, error) {
	if err := id.Validate(); err != nil {
		return "", err
	}
	target := mobileauth.Target{
		MachineID:        id.MachineID,
		BuildFingerprint: id.BuildFingerprint,
		WorkerVersion:    id.WorkerVersion,
		WorkerSHA256:     id.WorkerSHA256,
		Transport:        v1.MobileTransportOnDevice,
	}
	if err := target.Validate(); err != nil {
		return "", err
	}
	type grant struct {
		mobileauth.Target
		ExpiresAt string           `json:"expiresAt"`
		Accepted  v1.MobileProfile `json:"accepted"`
	}
	doc := struct {
		Version int     `json:"version"`
		Devices []grant `json:"devices"`
	}{
		Version: 1,
		Devices: []grant{{
			Target:    target,
			ExpiresAt: time.Now().UTC().AddDate(0, 0, 30).Format(time.RFC3339),
			Accepted: v1.MobileProfile{
				Target:        v1.MobileTargetInteractive,
				InputPolicy:   v1.MobilePolicyReadOnly,
				PrivilegeTier: v1.MobilePrivilegeAppSandbox,
				Observations: []string{
					v1.MobileObservationScreenshot,
					v1.MobileObservationWindows,
					v1.MobileObservationTree,
				},
				Actions: []v1.MobileActionSpec{},
			},
		}},
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	return string(append(data, '\n')), nil
}

func Pair(ctx context.Context, dataDir, serverURL, token, name string, allowInsecure bool, id Identity) (tunnel.Credentials, error) {
	if err := id.Validate(); err != nil {
		return tunnel.Credentials{}, err
	}
	if err := EnsureDataDir(dataDir); err != nil {
		return tunnel.Credentials{}, err
	}
	defaultShell := server.DefaultShellForBackend("android")
	capabilities := tunnel.Capabilities{
		Backends:     []string{"android"},
		OS:           "android",
		Arch:         id.Arch,
		DefaultShell: defaultShell,
		Machines: []tunnel.PairingMachine{{
			ID:           id.MachineID,
			Backend:      "android",
			State:        string(v1.Running),
			OS:           "android",
			Arch:         id.Arch,
			DefaultShell: defaultShell,
		}},
	}
	creds, err := tunnel.PairWithCapabilities(ctx, serverURL, token, name, allowInsecure, capabilities)
	if err != nil {
		return tunnel.Credentials{}, err
	}
	if err := tunnel.SaveCredentials(CredentialsPath(dataDir), creds); err != nil {
		return tunnel.Credentials{}, err
	}
	return creds, nil
}

func LoadCredentialsSummary(dataDir string) (paired bool, serverURL, nodePublicID string) {
	if validateDataDir(dataDir) != nil {
		return false, "", ""
	}
	creds, err := tunnel.LoadCredentials(CredentialsPath(dataDir))
	if err != nil {
		return false, "", ""
	}
	return true, creds.ServerURL, creds.NodePublicID
}

func ClearCredentials(dataDir string) error {
	if err := validateDataDir(dataDir); err != nil {
		return err
	}
	err := os.Remove(CredentialsPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func countPolicyGrants(dataDir string) int {
	if validateDataDir(dataDir) != nil {
		return 0
	}
	data, err := platform.ReadPrivateFile(PolicyPath(dataDir))
	if err != nil {
		return 0
	}
	var doc struct {
		Devices []json.RawMessage `json:"devices"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return 0
	}
	return len(doc.Devices)
}

func randomHexToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

type Node struct {
	mu           sync.Mutex
	running      bool
	stopping     bool
	stopped      chan struct{}
	dataDir      string
	machineID    string
	serverURL    string
	nodePublicID string
	instanceID   string
	startedAt    time.Time
	updatedAt    time.Time
	tunnelState  v1.TunnelState
	lastError    string
	readiness    Readiness
	backend      *Backend
	srv          *server.Server
	cancel       context.CancelFunc
	done         chan struct{}
	secrets      []string
}

func New() *Node {
	return &Node{tunnelState: v1.TunnelStopped}
}

func (n *Node) Start(cfg Config) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.running {
		return errors.New("node is already running")
	}
	prepared, err := n.prepareStart(&cfg)
	if err != nil {
		n.lastError = err.Error()
		n.updatedAt = time.Now().UTC()
		return err
	}
	now := time.Now().UTC()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	n.running = true
	n.dataDir = cfg.DataDir
	n.machineID = cfg.Identity.MachineID
	n.serverURL = prepared.creds.ServerURL
	n.nodePublicID = prepared.creds.NodePublicID
	n.instanceID = rand.Text()
	n.startedAt = now
	n.updatedAt = now
	n.tunnelState = v1.TunnelConnecting
	n.lastError = ""
	n.readiness = cfg.Readiness
	n.backend = prepared.backend
	n.srv = prepared.srv
	n.cancel = cancel
	n.done = done
	n.secrets = prepared.secrets

	go n.runTunnel(ctx, done, prepared.creds, prepared.srv, prepared.localToken, cfg.AllowInsecureHTTP)
	return nil
}

type preparedNode struct {
	creds      tunnel.Credentials
	localToken string
	backend    *Backend
	srv        *server.Server
	secrets    []string
}

func (n *Node) prepareStart(cfg *Config) (preparedNode, error) {
	secrets := []string{cfg.AuthToken}
	if err := cfg.Validate(); err != nil {
		return preparedNode{}, errors.New(sanitizeError(err, secrets...))
	}
	policyPath, err := EnsureDefaultPolicy(cfg.DataDir)
	if err != nil {
		return preparedNode{}, errors.New(sanitizeError(err, secrets...))
	}
	creds, err := tunnel.LoadCredentials(CredentialsPath(cfg.DataDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return preparedNode{}, errors.New("device is not paired")
		}
		return preparedNode{}, errors.New(sanitizeError(err, secrets...))
	}
	secrets = append(secrets, creds.TunnelToken)
	if err := creds.Validate(cfg.AllowInsecureHTTP); err != nil {
		return preparedNode{}, errors.New(sanitizeError(err, secrets...))
	}
	localToken, err := randomHexToken(32)
	if err != nil {
		return preparedNode{}, errors.New(sanitizeError(err, secrets...))
	}
	secrets = append(secrets, localToken)
	backend := NewBackend(*cfg)
	srv, err := server.New(server.Config{
		Token:            localToken,
		AllowAndroid:     true,
		MobilePolicyFile: policyPath,
		AndroidBackend:   backend,
		ConnectStatus:    n.connectStatus,
	})
	if err != nil {
		return preparedNode{}, errors.New(sanitizeError(err, secrets...))
	}
	return preparedNode{
		creds:      creds,
		localToken: localToken,
		backend:    backend,
		srv:        srv,
		secrets:    secrets,
	}, nil
}

func (n *Node) runTunnel(ctx context.Context, done chan struct{}, creds tunnel.Credentials, srv *server.Server, localToken string, allowInsecure bool) {
	defer close(done)
	err := tunnel.Run(ctx, tunnel.Config{
		Credentials:       creds,
		Handler:           srv,
		LocalServerToken:  localToken,
		AllowInsecureHTTP: allowInsecure,
		OnStateChange: func(state v1.TunnelState) {
			n.mu.Lock()
			if n.done == done {
				n.tunnelState = state
				n.updatedAt = time.Now().UTC()
				if state == v1.TunnelConnected {
					n.lastError = ""
				}
			}
			n.mu.Unlock()
		},
		OnDisconnect: func(disconnectErr error) {
			if disconnectErr == nil {
				return
			}
			n.mu.Lock()
			if n.done == done {
				n.lastError = sanitizeError(disconnectErr, n.secrets...)
				n.updatedAt = time.Now().UTC()
			}
			n.mu.Unlock()
		},
	})
	if err != nil {
		n.mu.Lock()
		if n.done == done {
			n.lastError = sanitizeError(err, n.secrets...)
			n.tunnelState = v1.TunnelStopped
			n.updatedAt = time.Now().UTC()
		}
		n.mu.Unlock()
	}
}

func (n *Node) Stop() error {
	n.mu.Lock()
	if !n.running {
		n.mu.Unlock()
		return nil
	}
	if n.stopping {
		stopped := n.stopped
		n.mu.Unlock()
		<-stopped
		return nil
	}
	n.stopping = true
	stopped := make(chan struct{})
	n.stopped = stopped
	cancel := n.cancel
	done := n.done
	srv := n.srv
	n.mu.Unlock()

	cancel()
	<-done
	var closeErr error
	if srv != nil {
		closeErr = srv.Close()
	}

	n.mu.Lock()
	n.running = false
	n.stopping = false
	n.stopped = nil
	n.backend = nil
	n.srv = nil
	n.cancel = nil
	n.done = nil
	n.secrets = nil
	n.tunnelState = v1.TunnelStopped
	n.updatedAt = time.Now().UTC()
	n.mu.Unlock()
	close(stopped)
	return closeErr
}

func (n *Node) IsRunning() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.running
}

func (n *Node) UpdateReadiness(r Readiness) {
	n.mu.Lock()
	n.readiness = r
	backend := n.backend
	n.mu.Unlock()
	if backend != nil {
		backend.UpdateReadiness(r)
	}
}

func (n *Node) Status(dataDir string) StatusSnapshot {
	n.mu.Lock()
	snapshot := StatusSnapshot{
		Running:            n.running,
		TunnelState:        string(n.tunnelState),
		LastError:          n.lastError,
		MachineID:          n.machineID,
		AccessibilityReady: n.readiness.AccessibilityReady,
		CanScreenshot:      n.readiness.CanScreenshot,
		PrivilegeTier:      v1.MobilePrivilegeAppSandbox,
	}
	if snapshot.TunnelState == "" {
		snapshot.TunnelState = string(v1.TunnelStopped)
	}
	activeDir := n.dataDir
	if n.running {
		snapshot.Paired = true
		snapshot.ServerURL = n.serverURL
		snapshot.NodePublicID = n.nodePublicID
	}
	n.mu.Unlock()

	if dataDir == "" {
		dataDir = activeDir
	}
	if dataDir != "" {
		if !snapshot.Running {
			snapshot.Paired, snapshot.ServerURL, snapshot.NodePublicID = LoadCredentialsSummary(dataDir)
		}
		snapshot.PolicyGrants = countPolicyGrants(dataDir)
	}
	return snapshot
}

func (n *Node) connectStatus() v1.ConnectStatus {
	n.mu.Lock()
	defer n.mu.Unlock()
	return v1.ConnectStatus{
		OperationRevision: v1.OperationWireRevision, Version: 1,
		InstanceID:     n.instanceID,
		PID:            os.Getpid(),
		ProcessRunning: n.running,
		TunnelState:    n.tunnelState,
		StartedAt:      n.startedAt,
		UpdatedAt:      n.updatedAt,
	}
}
