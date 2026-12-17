// Package server adapts Machine Core to an authenticated, single-operator API.
// It owns no execution records or scheduling decisions.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/mobileauth"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/android"
)

const maxJSON = 12 << 20

var (
	errNotFound      = errors.New("resource not found")
	errDenied        = errors.New("request is outside the configured resource policy")
	errDisabled      = errors.New("capability is not enabled")
	resourceID       = regexp.MustCompile("^[a-f0-9]{64}$")
	androidMachineID = regexp.MustCompile("^android-[a-f0-9]{64}$")
	workspaceID      = regexp.MustCompile("^gam-workspace-[a-f0-9]{32}$")
	operationID      = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$")
)

type Config struct {
	Token                      string
	Workspace                  string
	StateDir                   string
	WorkerPath                 string
	MaxUploadBytes             int64  // 0 selects machine.MaxUploadBytes; maximum is machine.MaxUploadCeilingBytes.
	ContainerRuntime           string // "", "docker" (default), or "wslc" (Windows WSL Containers)
	DockerScope                string // explicit operator-configured, persistent resource scope
	DockerHost                 string
	WSLCOptions                machine.WSLCOptions
	AllowedImages              []string
	AllowBridge                bool
	AllowHostDesktop           bool
	DesktopPolicyFile          string // Empty preserves legacy access only. A file makes all desktop grants explicit.
	AllowAndroid               bool
	AndroidBackend             AndroidBackend
	ADBExecutable              string
	AndroidAgentJAR            string
	AndroidGuestDir            string
	EmulatorExecutable         string
	MobilePolicyFile           string
	AllowAndroidRoot           bool
	AllowAndroidDeviceOwner    bool
	AllowAndroidInsecureTCP    bool
	AllowAndroidVirtualDisplay bool
	AllowAndroidSandbox        bool
	BrowserExecutable          string
	BrowserOrigins             []string
	ConnectStatus              func() v1.ConnectStatus // Optional connect runtime snapshot; must support concurrent calls.
}

type Server struct {
	token                  [32]byte
	local                  *machine.Local
	ops                    *machine.Operations
	stateDir               string
	workerPath             string
	localCreatedAt         time.Time
	localRootsMu           sync.RWMutex
	localRoots             map[string]*localRootEntry
	docker                 machine.ContainerBackend
	android                AndroidBackend
	androidGuest           guestIOBackend
	containerRuntime       string
	images                 map[string]bool
	allowBridge            bool
	allowHostDesktop       bool
	desktopPolicy          desktopauth.Source
	desktopPolicySet       bool
	mobilePolicy           mobileauth.Source
	mobileFlags            mobileauth.RuntimeFlags
	maxUploadBytes         int64
	ctx                    context.Context
	cancel                 context.CancelFunc
	mux                    *http.ServeMux
	closeOnce              sync.Once
	closeErr               error
	duplexMu               sync.Mutex
	duplex                 sync.WaitGroup
	computerAdmission      sync.Mutex // startup, teardown and Machine lifecycle
	computerMu             sync.Mutex // computers only, taken after computerAdmission when both are needed
	computers              map[string]*computerSession
	computerCloseErr       error // first teardown failure, protected by computerAdmission
	browserExecutable      string
	browserOrigins         map[string]bool
	newBrowser             func(context.Context, string) (browserSurface, error)
	hostDesktopReady       func() bool
	newHostDesktop         func(context.Context, machine.HostDesktopOptions) (hostDesktopSurface, error)
	discoverHostDesktops   func(context.Context, func(string) bool) (v1.DesktopDiscovery, error)
	startStrictHostDesktop func(context.Context, machine.StrictDesktopOptions) (*machine.StrictDesktopSession, v1.DesktopSession, error)
	connectStatus          func() v1.ConnectStatus
}

func New(cfg Config) (*Server, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{token: sha256.Sum256([]byte(cfg.Token)), localRoots: make(map[string]*localRootEntry), images: map[string]bool{}, allowBridge: cfg.AllowBridge, ctx: ctx, cancel: cancel, mux: http.NewServeMux()}
	s.maxUploadBytes = cfg.MaxUploadBytes
	s.connectStatus = cfg.ConnectStatus
	s.allowHostDesktop = cfg.AllowHostDesktop
	s.hostDesktopReady = machine.HostDesktopAvailable
	s.discoverHostDesktops = machine.DiscoverHostDesktops
	s.startStrictHostDesktop = machine.StartStrictHostDesktop
	s.newHostDesktop = func(ctx context.Context, opts machine.HostDesktopOptions) (hostDesktopSurface, error) {
		return machine.StartHostDesktop(ctx, opts)
	}
	if s.maxUploadBytes == 0 {
		s.maxUploadBytes = machine.MaxUploadBytes
	}
	s.computers = make(map[string]*computerSession)
	s.browserExecutable = cfg.BrowserExecutable
	s.newBrowser = func(ctx context.Context, executable string) (browserSurface, error) {
		return machine.OpenBrowser(ctx, executable)
	}
	s.browserOrigins = make(map[string]bool)
	if err := s.configurePolicies(cfg); err != nil {
		cancel()
		return nil, err
	}
	if err := s.openBackends(cfg); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	s.routes()
	return s, nil
}

func validateConfig(cfg Config) error {
	if cfg.MaxUploadBytes < 0 || cfg.MaxUploadBytes > machine.MaxUploadCeilingBytes {
		return fmt.Errorf("MaxUploadBytes must be between 1 and %d (0 uses the default)", machine.MaxUploadCeilingBytes)
	}
	if len(cfg.Token) < 32 || strings.ContainsAny(cfg.Token, " \t\r\n") {
		return errors.New("token must be at least 32 non-whitespace characters")
	}
	if cfg.Workspace == "" && cfg.DockerScope == "" && !cfg.AllowAndroid {
		return errors.New("at least one backend must be explicitly configured")
	}
	if cfg.DockerScope != "" && len(cfg.AllowedImages) == 0 {
		return errors.New("docker requires an explicit image allowlist")
	}
	if err := validateContainerRuntimeConfig(cfg); err != nil {
		return err
	}
	if err := validateAndroidConfig(cfg); err != nil {
		return err
	}
	return validateBrowserConfig(cfg)
}

func validateBrowserConfig(cfg Config) error {
	if cfg.BrowserExecutable != "" && cfg.Workspace == "" {
		return errors.New("browser requires a configured local workspace")
	}
	if cfg.BrowserExecutable == "" && len(cfg.BrowserOrigins) > 0 {
		return errors.New("browser origins require browser executable")
	}
	return nil
}

func hasAndroidConfig(cfg Config) bool {
	return cfg.AndroidBackend != nil || cfg.ADBExecutable != "" || cfg.AndroidAgentJAR != "" || cfg.AndroidGuestDir != "" || cfg.EmulatorExecutable != "" ||
		cfg.MobilePolicyFile != "" || cfg.AllowAndroidRoot || cfg.AllowAndroidDeviceOwner || cfg.AllowAndroidInsecureTCP ||
		cfg.AllowAndroidVirtualDisplay || cfg.AllowAndroidSandbox
}

func validateAndroidConfig(cfg Config) error {
	if !cfg.AllowAndroid {
		if hasAndroidConfig(cfg) {
			return errors.New("android flags require AllowAndroid")
		}
		return nil
	}
	if cfg.AndroidBackend != nil && (cfg.ADBExecutable != "" || cfg.AndroidAgentJAR != "" || cfg.AllowAndroidSandbox) {
		return errors.New("AndroidBackend cannot be combined with ADBExecutable, AndroidAgentJAR, or AllowAndroidSandbox")
	}
	if cfg.MobilePolicyFile == "" {
		return errors.New("AllowAndroid requires an explicit MobilePolicyFile")
	}
	return nil
}

func validateContainerRuntimeConfig(cfg Config) error {
	switch cfg.ContainerRuntime {
	case "", "docker":
		if cfg.WSLCOptions.Executable != "" || cfg.WSLCOptions.Session != "" || cfg.WSLCOptions.WorkspaceVHDBytes != 0 || cfg.WSLCOptions.AllowUnboundedPids {
			return errors.New("WSLC options require ContainerRuntime=wslc")
		}
		return nil
	case "wslc":
		if cfg.DockerScope == "" {
			return errors.New("ContainerRuntime=wslc requires an explicit DockerScope")
		}
		if cfg.DockerHost != "" {
			return errors.New("DockerHost cannot be used with ContainerRuntime=wslc")
		}
		if !cfg.WSLCOptions.AllowUnboundedPids {
			return machine.ErrWSLCPidsUnsupported
		}
		return nil
	default:
		return fmt.Errorf("unsupported container runtime %q (expected docker or wslc)", cfg.ContainerRuntime)
	}
}

func (s *Server) configurePolicies(cfg Config) error {
	policy, err := desktopauth.Open(cfg.DesktopPolicyFile, cfg.Workspace)
	if err != nil {
		return fmt.Errorf("desktop policy: %w", err)
	}
	s.desktopPolicy = policy
	s.desktopPolicySet = cfg.DesktopPolicyFile != ""
	if cfg.MobilePolicyFile != "" {
		mobilePolicy, err := mobileauth.Open(cfg.MobilePolicyFile, cfg.Workspace)
		if err != nil {
			return fmt.Errorf("mobile policy: %w", err)
		}
		s.mobilePolicy = mobilePolicy
	}
	s.mobileFlags = mobileauth.RuntimeFlags{
		AllowRoot:           cfg.AllowAndroidRoot,
		AllowDeviceOwner:    cfg.AllowAndroidDeviceOwner,
		AllowInsecureTCP:    cfg.AllowAndroidInsecureTCP,
		AllowVirtualDisplay: cfg.AllowAndroidVirtualDisplay,
		AllowSandbox:        cfg.AllowAndroidSandbox,
	}
	for _, raw := range cfg.BrowserOrigins {
		origin, err := browserOrigin(raw)
		if err != nil || origin != strings.TrimSuffix(strings.ToLower(raw), "/") {
			return errors.New("browser origin must be an HTTP(S) origin without path or query")
		}
		s.browserOrigins[origin] = true
	}
	for _, image := range cfg.AllowedImages {
		if image == "" {
			return errors.New("empty allowed image")
		}
		s.images[image] = true
	}
	return nil
}

func (s *Server) openBackends(cfg Config) error {
	if cfg.Workspace != "" {
		if cfg.WorkerPath == "" {
			return errors.New("worker path required for local operations")
		}
		var err error
		s.local, err = machine.OpenLocal(cfg.Workspace)
		if err != nil {
			return err
		}
		s.ops, err = machine.OpenOperations(machine.OperationConfig{Workspace: cfg.Workspace, StateDir: cfg.StateDir, WorkerPath: cfg.WorkerPath})
		if err != nil {
			return err
		}
		s.stateDir, _, err = platform.ResolveStateDir(cfg.StateDir)
		if err != nil {
			return err
		}
		s.workerPath = cfg.WorkerPath
		s.localCreatedAt = time.Now().UTC()
		s.loadLocalRoots()
	}
	if cfg.DockerScope != "" {
		var err error
		s.containerRuntime = cfg.ContainerRuntime
		if s.containerRuntime == "" {
			s.containerRuntime = "docker"
		}
		if cfg.ContainerRuntime == "wslc" {
			s.docker, err = machine.OpenScopedWSLC(cfg.WSLCOptions, cfg.DockerScope)
		} else {
			s.docker, err = machine.OpenScopedDocker(cfg.DockerHost, cfg.DockerScope)
		}
		if err != nil {
			return err
		}
	}
	if cfg.AllowAndroid {
		if cfg.AndroidBackend != nil {
			s.android = cfg.AndroidBackend
			return nil
		}
		backend, err := android.Open(android.Options{
			ADBExecutable:       cfg.ADBExecutable,
			AgentJAR:            cfg.AndroidAgentJAR,
			GuestDir:            cfg.AndroidGuestDir,
			EmulatorExecutable:  cfg.EmulatorExecutable,
			AllowRoot:           cfg.AllowAndroidRoot,
			AllowVirtualDisplay: cfg.AllowAndroidVirtualDisplay,
			AllowSandbox:        cfg.AllowAndroidSandbox,
			AllowInsecureTCP:    cfg.AllowAndroidInsecureTCP,
		})
		if err != nil {
			return err
		}
		s.android = backend
		if cfg.AllowAndroidSandbox {
			s.androidGuest = machine.NewAndroidGuest(backend)
		}
	}
	return nil
}

type guestIOBackend interface {
	List(context.Context, string, string) ([]machine.Entry, error)
	MkdirAll(context.Context, string, string) error
	RemoveFile(context.Context, string, string) error
	UploadWithLimit(context.Context, string, string, io.Reader, int64) (int64, error)
	Download(context.Context, string, string, io.Writer) (int64, error)
	SearchFiles(context.Context, string, machine.SearchFilesRequest) (machine.SearchFilesResponse, error)
	PatchFile(context.Context, string, machine.PatchFileRequest) (machine.PatchFileResponse, error)
	SubmitOperation(context.Context, string, string, machine.OperationRequest) (machine.OperationReceipt, error)
	QueryOperation(context.Context, string, string) (machine.OperationReceipt, error)
	CancelOperation(context.Context, string, string) (machine.OperationReceipt, error)
	ReadOperationOutput(context.Context, string, string, string, int64, int) (machine.OutputChunk, error)
	StartTerminal(context.Context, string, machine.Command, machine.TerminalSize) (*machine.ContainerTerminal, error)
}

var (
	_ guestIOBackend = machine.ContainerBackend(nil)
	_ guestIOBackend = (*machine.AndroidGuest)(nil)
)

func (s *Server) remoteIO(backend string) guestIOBackend {
	if backend == "android" {
		return s.androidGuest
	}
	return s.docker
}

// BeginShutdown cancels active requests, including upgraded connections.
func (s *Server) BeginShutdown() {
	s.duplexMu.Lock()
	s.cancel()
	s.duplexMu.Unlock()
}

var errDuplexShutdown = errors.New("service is shutting down")

// Admit each interactive connection once, before upgrade or tunnel Ready.
func (s *Server) withDuplex(parent context.Context, serve func(context.Context) error) error {
	s.duplexMu.Lock()
	if s.ctx.Err() != nil {
		s.duplexMu.Unlock()
		return errDuplexShutdown
	}
	s.duplex.Add(1)
	s.duplexMu.Unlock()
	defer s.duplex.Done()
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() { stop(); cancel() }()
	return serve(ctx)
}

// Close cancels active interactive connections and releases handles. Detached
// durable operations intentionally survive closing/restarting the server.
func (s *Server) Close() error {
	s.closeOnce.Do(func() {
		s.BeginShutdown()
		s.duplex.Wait()
		s.closeErr = s.closeComputers()
		s.closeErr = errors.Join(s.closeErr, s.closeLocalRoots())
		if s.local != nil {
			s.closeErr = errors.Join(s.closeErr, s.local.Close())
		}
		if s.docker != nil {
			s.closeErr = errors.Join(s.closeErr, s.docker.Close())
		}
		if s.android != nil {
			s.closeErr = errors.Join(s.closeErr, s.android.Close())
		}
	})
	return s.closeErr
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if s.ctx.Err() != nil {
		fail(w, 503, "shutdown", errors.New("service is shutting down"), nil)
		return
	}
	if r.URL.Path == "/healthz" && r.Method == "GET" {
		jsonResponse(w, 200, map[string]string{
			"status": "ok", "os": runtime.GOOS, "arch": runtime.GOARCH,
			"defaultShell": DefaultShellForBackend("local"),
		})
		return
	}
	raw, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	provided := sha256.Sum256([]byte(raw))
	if !ok || subtle.ConstantTimeCompare(s.token[:], provided[:]) != 1 {
		w.Header().Set("WWW-Authenticate", `Bearer realm="gam"`)
		fail(w, http.StatusUnauthorized, "unauthorized", errors.New("valid bearer token required"), nil)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() { stop(); cancel() }()
	s.mux.ServeHTTP(w, r.WithContext(ctx))
}

func jsonResponse(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		// The status is committed; a second response would corrupt the body.
		log.Printf("GAM: write JSON response: %v", err)
	}
}

func fail(w http.ResponseWriter, status int, code string, err error, receipt *machine.OperationReceipt) {
	jsonResponse(w, status, v1.Error{Code: code, Message: err.Error(), Receipt: receipt})
}

func respondError(w http.ResponseWriter, err error, receipt *machine.OperationReceipt) {
	if status, code := desktopError(err); code != "" {
		fail(w, status, code, err, nil)
		return
	}
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, machine.ErrUnmanagedResource), errors.Is(err, os.ErrNotExist):
		fail(w, 404, "not_found", errNotFound, nil)
	case errors.Is(err, errDenied), errors.Is(err, machine.ErrNavigationDenied):
		fail(w, 403, "denied", err, nil)
	case errors.Is(err, errDisabled):
		fail(w, 409, "disabled", err, nil)
	case errors.Is(err, machine.ErrOperationConflict), errors.Is(err, machine.ErrConflict):
		fail(w, 409, "conflict", err, receipt)
	case errors.Is(err, machine.ErrManualControl):
		fail(w, 409, "manual_control", err, nil)
	case errors.Is(err, machine.ErrObservationRequired):
		fail(w, 409, "observation_required", err, nil)
	case errors.Is(err, machine.ErrOperationUnknown), errors.Is(err, machine.ErrOutcomeUnknown):
		fail(w, 503, "outcome_unknown", err, receipt)
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		fail(w, 504, "timeout", err, receipt)
	case errors.Is(err, machine.ErrUploadLimit), errors.Is(err, machine.ErrFileTooLarge):
		fail(w, 413, "too_large", err, nil)
	case errors.Is(err, machine.ErrInvalidPath):
		fail(w, 400, "invalid_path", err, nil)
	case errors.Is(err, machine.ErrInvalidFileRequest):
		fail(w, 400, "invalid_request", err, nil)
	case errors.Is(err, machine.ErrInvalidOperationID):
		fail(w, 400, "invalid_id", err, nil)
	default:
		var size *http.MaxBytesError
		if errors.As(err, &size) {
			fail(w, 413, "too_large", err, nil)
			return
		}
		fail(w, 422, "operation_failed", err, receipt)
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	return readJSONBody(w, r, dst, false)
}

func readJSONBody(w http.ResponseWriter, r *http.Request, dst any, optional bool) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if optional && errors.Is(err, io.EOF) {
			return true
		}
		var size *http.MaxBytesError
		if errors.As(err, &size) {
			fail(w, 413, "too_large", err, nil)
			return false
		}
		fail(w, 400, "invalid_json", err, nil)
		return false
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		fail(w, 400, "invalid_json", errors.New("expected one JSON value"), nil)
		return false
	}
	return true
}

func (s *Server) routes() {
	h := s.mux.HandleFunc
	if s.connectStatus != nil {
		h("GET /v1/management/status", func(w http.ResponseWriter, _ *http.Request) {
			jsonResponse(w, http.StatusOK, s.connectStatus())
		})
	}
	h("GET /v1/machines", s.listMachines)
	h("POST /v1/machines", s.createMachine)
	h("GET /v1/machines/{machine}", s.inspectMachine)
	h("DELETE /v1/machines/{machine}", s.removeMachine)
	h("POST /v1/machines/{machine}/start", s.startMachine)
	h("POST /v1/machines/{machine}/stop", s.stopMachine)
	h("GET /v1/workspaces", s.listWorkspaces)
	h("POST /v1/workspaces", s.createWorkspace)
	h("DELETE /v1/workspaces/{workspace}", s.removeWorkspace)
	h("GET /v1/machines/{machine}/files", s.listFiles)
	h("POST /v1/machines/{machine}/files/search", s.searchFiles)
	h("POST /v1/machines/{machine}/files/patch", s.patchFile)
	h("GET /v1/machines/{machine}/file", s.download)
	h("PUT /v1/machines/{machine}/file", s.upload)
	h("DELETE /v1/machines/{machine}/file", s.removeFile)
	h("POST /v1/machines/{machine}/directories", s.mkdir)
	h("PUT /v1/machines/{machine}/operations/{operation}", s.submit)
	h("GET /v1/machines/{machine}/operations/{operation}", s.query)
	h("POST /v1/machines/{machine}/operations/{operation}/cancel", s.cancelOperation)
	h("GET /v1/machines/{machine}/operations/{operation}/output", s.output)
	h("GET /v1/machines/{machine}/operations/{operation}/events", s.events)
	h("GET /v1/machines/{machine}/terminal", s.terminal)
	s.localRootRoutes()
	s.previewRoutes()
	s.computerRoutes()
}

func (s *Server) localInfo() v1.Machine {
	i := s.local.Info()
	return v1.Machine{
		ID: "local", Name: defaultLocalRootName(i.Workspace), Backend: "local", Workspace: "local", LocalPath: i.Workspace, State: i.State,
		Terminal: true, Browser: s.browserExecutable != "",
		Desktop: s.legacyDesktopAllowed("local") && s.hostDesktopReady(),
		OS:      runtime.GOOS, Arch: runtime.GOARCH, DefaultShell: DefaultShellForBackend("local"),
	}
}

func (s *Server) containerInfo(i machine.ContainerInfo) v1.Machine {
	backend := i.Backend
	if backend == "" {
		backend = "container"
	}
	return v1.Machine{
		ID: i.ID, Backend: backend, Workspace: i.Workspace, State: i.State, Image: i.Image,
		Terminal: i.Guest, Desktop: i.Desktop && s.legacyDesktopAllowed(i.ID),
		OS: "linux", DefaultShell: DefaultShellForBackend(backend),
	}
}

func (s *Server) target(ctx context.Context, id string) (v1.Machine, error) {
	if id == "local" && s.local != nil {
		return s.localInfo(), nil
	}
	if localRootID.MatchString(id) {
		if m, ok := s.localRootInfo(id); ok {
			return m, nil
		}
		return v1.Machine{}, errNotFound
	}
	if s.android != nil && androidMachineID.MatchString(id) {
		return s.androidTarget(ctx, id)
	}
	if s.docker == nil || !resourceID.MatchString(id) {
		return v1.Machine{}, errNotFound
	}
	i, err := s.docker.Inspect(ctx, id)
	if err != nil {
		return v1.Machine{}, err
	}
	return s.containerInfo(i), nil
}

func (s *Server) getTarget(w http.ResponseWriter, r *http.Request) (v1.Machine, bool) {
	m, err := s.target(r.Context(), r.PathValue("machine"))
	if err != nil {
		respondError(w, err, nil)
		return m, false
	}
	return m, true
}

// File and operation handlers only need routing information. Skip shell and
// desktop discovery for a configured local workspace, but still inspect containers.
type ioTarget struct {
	ID, Backend string
	local       *machine.Local
	ops         *machine.Operations
}

func (s *Server) getIOTarget(w http.ResponseWriter, r *http.Request) (ioTarget, bool) {
	return s.getIOTargetKind(w, r, "files")
}

func (s *Server) getIOTargetKind(w http.ResponseWriter, r *http.Request, kind string) (ioTarget, bool) {
	id := r.PathValue("machine")
	if local, ops, ok := s.localTarget(id); ok {
		return ioTarget{ID: id, Backend: "local", local: local, ops: ops}, true
	}
	if s.android != nil && androidMachineID.MatchString(id) {
		m, err := s.authorizeAndroidSandbox(r.Context(), id, kind)
		if err != nil {
			respondError(w, err, nil)
			return ioTarget{}, false
		}
		return ioTarget{ID: m.ID, Backend: "android"}, true
	}
	m, ok := s.getTarget(w, r)
	if !ok {
		return ioTarget{}, false
	}
	return ioTarget{ID: m.ID, Backend: m.Backend}, true
}

func (s *Server) listMachines(w http.ResponseWriter, r *http.Request) {
	_, items, err := s.Capabilities(r.Context())
	if err != nil {
		respondError(w, err, nil)
		return
	}
	jsonResponse(w, 200, items)
}

func (s *Server) createMachine(w http.ResponseWriter, r *http.Request) {
	if s.docker == nil {
		respondError(w, errDisabled, nil)
		return
	}
	var req v1.CreateMachine
	if !readJSON(w, r, &req) {
		return
	}
	if !s.images[req.Image] || (req.NetworkMode == "bridge" && !s.allowBridge) {
		respondError(w, errDenied, nil)
		return
	}
	if !workspaceID.MatchString(req.Workspace) {
		respondError(w, errNotFound, nil)
		return
	}
	info, err := s.docker.Create(r.Context(), req.ContainerConfig())
	if err != nil {
		// A known resource ID is retained even when the final inspect fails.
		if info.ID != "" {
			jsonResponse(w, 202, s.containerInfo(info))
			return
		}
		respondError(w, err, nil)
		return
	}
	jsonResponse(w, 201, s.containerInfo(info))
}

func (s *Server) inspectMachine(w http.ResponseWriter, r *http.Request) {
	if m, ok := s.getTarget(w, r); ok {
		jsonResponse(w, 200, m)
	}
}

func (s *Server) lifecycle(w http.ResponseWriter, r *http.Request, action string) {
	m, ok := s.getTarget(w, r)
	if !ok {
		return
	}
	if m.Backend == "local" || m.Backend == "android" {
		respondError(w, errDenied, nil)
		return
	}
	s.computerAdmission.Lock()
	defer s.computerAdmission.Unlock()
	if s.ctx.Err() != nil {
		fail(w, http.StatusServiceUnavailable, "shutdown", errDuplexShutdown, nil)
		return
	}
	if action == "stop" || action == "remove" {
		if err := s.closeComputersLocked(m.ID); err != nil {
			s.recordComputerCloseError(err)
		}
	}
	var err error
	switch action {
	case "start":
		err = s.docker.Start(r.Context(), m.ID)
	case "stop":
		err = s.docker.Stop(r.Context(), m.ID)
	case "remove":
		err = s.docker.Remove(r.Context(), m.ID)
	}
	if err != nil {
		respondError(w, err, nil)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) startMachine(w http.ResponseWriter, r *http.Request)  { s.lifecycle(w, r, "start") }
func (s *Server) stopMachine(w http.ResponseWriter, r *http.Request)   { s.lifecycle(w, r, "stop") }
func (s *Server) removeMachine(w http.ResponseWriter, r *http.Request) { s.lifecycle(w, r, "remove") }

func (s *Server) listWorkspaces(w http.ResponseWriter, r *http.Request) {
	list := []v1.Workspace{}
	if s.local != nil {
		list = append(list, v1.Workspace{ID: "local"})
	}
	if s.docker != nil {
		items, err := s.docker.ListWorkspaces(r.Context())
		if err != nil {
			respondError(w, err, nil)
			return
		}
		for _, id := range items {
			list = append(list, v1.Workspace{ID: id})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	jsonResponse(w, 200, list)
}

func (s *Server) createWorkspace(w http.ResponseWriter, r *http.Request) {
	if s.docker == nil {
		respondError(w, errDisabled, nil)
		return
	}
	id, err := s.docker.CreateWorkspace(r.Context())
	if err != nil {
		// Create returns an intended name even when acknowledgement is lost.
		// Do not claim that it exists; list can reconcile it.
		fail(w, 503, "outcome_unknown", fmt.Errorf("workspace %s: %w", id, err), nil)
		return
	}
	jsonResponse(w, 201, v1.Workspace{ID: id})
}

func (s *Server) removeWorkspace(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("workspace")
	if s.docker == nil || !workspaceID.MatchString(id) {
		respondError(w, errNotFound, nil)
		return
	}
	if err := s.docker.RemoveWorkspace(r.Context(), id); err != nil {
		respondError(w, err, nil)
		return
	}
	w.WriteHeader(204)
}

func pathParam(r *http.Request) string { return r.URL.Query().Get("path") }

func (s *Server) listFiles(w http.ResponseWriter, r *http.Request) {
	m, ok := s.getIOTarget(w, r)
	if !ok {
		return
	}
	name := pathParam(r)
	if name == "" {
		name = "."
	}
	var entries []machine.Entry
	var err error
	if m.Backend == "local" {
		entries, err = m.local.List(name)
	} else {
		entries, err = s.remoteIO(m.Backend).List(r.Context(), m.ID, name)
	}
	if err != nil {
		respondError(w, err, nil)
		return
	}
	if entries == nil {
		entries = []machine.Entry{}
	}
	jsonResponse(w, 200, entries)
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	m, ok := s.getIOTarget(w, r)
	if !ok {
		return
	}
	body := http.MaxBytesReader(w, r.Body, s.maxUploadBytes)
	defer func() {
		if err := body.Close(); err != nil {
			log.Printf("GAM: close upload body: %v", err)
		}
	}()
	var n int64
	var digest string
	var err error
	ifMatch := r.Header.Get("If-Match-SHA256")
	if ifMatch == "" {
		ifMatch = r.URL.Query().Get("if_match_sha256")
	}
	if ifMatch != "" {
		decoded, decodeErr := hex.DecodeString(ifMatch)
		if decodeErr != nil || len(decoded) != sha256.Size {
			respondError(w, fmt.Errorf("%w: if_match_sha256 must contain exactly 64 hex characters", machine.ErrInvalidFileRequest), nil)
			return
		}
		ifMatch = strings.ToLower(ifMatch)
	}
	opts := machine.UploadOptions{MaxBytes: s.maxUploadBytes, IfMatchSHA256: ifMatch}
	if m.Backend == "local" {
		n, digest, err = m.local.UploadWithOptions(pathParam(r), body, opts)
	} else if guest := s.remoteIO(m.Backend); ifMatch != "" {
		if checked, ok := guest.(machine.CheckedUploadBackend); ok {
			n, digest, err = checked.UploadWithOptions(r.Context(), m.ID, pathParam(r), body, opts)
		} else {
			err = errDisabled
		}
	} else {
		// Preserve the existing guest protocol and third-party backends for
		// unchecked uploads, computing the digest as their source is consumed.
		hash := sha256.New()
		n, err = guest.UploadWithLimit(r.Context(), m.ID, pathParam(r), io.TeeReader(body, hash), s.maxUploadBytes)
		digest = hex.EncodeToString(hash.Sum(nil))
	}
	if err != nil {
		respondError(w, err, nil)
		return
	}
	jsonResponse(w, 200, v1.Transfer{Bytes: n, SHA256: digest})
}

type downloadWriter struct {
	w       http.ResponseWriter
	started bool
}

func (d *downloadWriter) Write(p []byte) (int, error) {
	if err := setWriteDeadline(d.w, 15*time.Second); err != nil {
		return 0, err
	}
	d.started = true
	return d.w.Write(p)
}

func setWriteDeadline(w http.ResponseWriter, timeout time.Duration) error {
	err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(timeout))
	if errors.Is(err, http.ErrNotSupported) {
		// In-memory writers and middleware may not expose deadline control.
		return nil
	}
	return err
}

func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	m, ok := s.getIOTarget(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Trailer", "Gam-Error")
	d := &downloadWriter{w: w}
	var err error
	if m.Backend == "local" {
		_, err = m.local.Download(pathParam(r), d)
	} else {
		_, err = s.remoteIO(m.Backend).Download(r.Context(), m.ID, pathParam(r), d)
	}
	if err != nil {
		if !d.started {
			w.Header().Del("Trailer")
			respondError(w, err, nil)
			return
		}
		// Once streaming begins an error must travel in the declared trailer.
		w.Header().Set("Gam-Error", "download_failed")
		return
	}
	if !d.started {
		w.WriteHeader(200)
	}
}

func (s *Server) changePath(w http.ResponseWriter, r *http.Request, mkdir bool) {
	m, ok := s.getIOTarget(w, r)
	if !ok {
		return
	}
	name := pathParam(r)
	var err error
	if m.Backend == "local" {
		if mkdir {
			err = m.local.MkdirAll(name)
		} else {
			err = m.local.Remove(name)
		}
	} else {
		if mkdir {
			err = s.remoteIO(m.Backend).MkdirAll(r.Context(), m.ID, name)
		} else {
			err = s.remoteIO(m.Backend).RemoveFile(r.Context(), m.ID, name)
		}
	}
	if err != nil {
		respondError(w, err, nil)
		return
	}
	w.WriteHeader(204)
}
func (s *Server) mkdir(w http.ResponseWriter, r *http.Request)      { s.changePath(w, r, true) }
func (s *Server) removeFile(w http.ResponseWriter, r *http.Request) { s.changePath(w, r, false) }

func (s *Server) operationTarget(w http.ResponseWriter, r *http.Request) (ioTarget, string, bool) {
	id := r.PathValue("operation")
	if !operationID.MatchString(id) {
		fail(w, 400, "invalid_id", errors.New("invalid operation ID"), nil)
		return ioTarget{}, "", false
	}
	m, ok := s.getIOTargetKind(w, r, "operations")
	return m, id, ok
}

func (s *Server) submit(w http.ResponseWriter, r *http.Request) {
	m, id, ok := s.operationTarget(w, r)
	if !ok {
		return
	}
	var req v1.OperationRequest
	if !readJSON(w, r, &req) {
		return
	}
	if _, err := v1.OperationCommands(req); err != nil {
		fail(w, 400, "invalid_request", err, nil)
		return
	}
	var receipt machine.OperationReceipt
	var err error
	if m.Backend == "local" {
		receipt, err = m.ops.Submit(r.Context(), id, req)
	} else {
		receipt, err = s.remoteIO(m.Backend).SubmitOperation(r.Context(), m.ID, id, req)
	}
	sendReceipt(w, receipt, err)
}

func sendReceipt(w http.ResponseWriter, r machine.OperationReceipt, err error) {
	if err != nil {
		var receipt *machine.OperationReceipt
		if r.ID != "" {
			receipt = &r
		}
		respondError(w, err, receipt)
		return
	}
	jsonResponse(w, 200, r)
}

func (s *Server) readReceipt(ctx context.Context, m ioTarget, id string) (machine.OperationReceipt, error) {
	if m.Backend == "local" {
		return m.ops.Query(id)
	}
	return s.remoteIO(m.Backend).QueryOperation(ctx, m.ID, id)
}

func (s *Server) query(w http.ResponseWriter, r *http.Request) {
	m, id, ok := s.operationTarget(w, r)
	if !ok {
		return
	}
	receipt, err := s.readReceipt(r.Context(), m, id)
	sendReceipt(w, receipt, err)
}

func (s *Server) cancelOperation(w http.ResponseWriter, r *http.Request) {
	m, id, ok := s.operationTarget(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	var receipt machine.OperationReceipt
	var err error
	if m.Backend == "local" {
		receipt, err = m.ops.Cancel(ctx, id)
	} else {
		receipt, err = s.remoteIO(m.Backend).CancelOperation(ctx, m.ID, id)
	}
	sendReceipt(w, receipt, err)
}

func (s *Server) readOutput(ctx context.Context, m ioTarget, id, stream string, offset int64, limit int) (machine.OutputChunk, error) {
	if m.Backend == "local" {
		return m.ops.ReadOutput(id, stream, offset, limit)
	}
	return s.remoteIO(m.Backend).ReadOperationOutput(ctx, m.ID, id, stream, offset, limit)
}

func number(r *http.Request, name string, def int64) (int64, error) {
	value := r.URL.Query().Get(name)
	if value == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid %s", name)
	}
	return n, nil
}

func (s *Server) output(w http.ResponseWriter, r *http.Request) {
	m, id, ok := s.operationTarget(w, r)
	if !ok {
		return
	}
	stream := r.URL.Query().Get("stream")
	if stream == "" {
		stream = "stdout"
	}
	offset, e := number(r, "offset", 0)
	limit, e2 := number(r, "limit", machine.MaxOutputChunk)
	if e != nil || e2 != nil || limit == 0 || limit > machine.MaxOutputChunk || (stream != "stdout" && stream != "stderr") {
		fail(w, 400, "invalid_range", errors.New("invalid stream, offset or limit"), nil)
		return
	}
	chunk, err := s.readOutput(r.Context(), m, id, stream, offset, int(limit))
	if err != nil {
		respondError(w, err, nil)
		return
	}
	jsonResponse(w, 200, chunk)
}
