package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

const localRootsFileName = "local-roots.json"

var localRootID = regexp.MustCompile("^local-root-[a-f0-9]{16}$")

type localRootEntry struct {
	meta  v1.LocalRoot
	local *machine.Local
	ops   *machine.Operations
}

type persistedLocalRoots struct {
	Version int            `json:"version"`
	Roots   []v1.LocalRoot `json:"roots"`
}

func (s *Server) localRootRoutes() {
	s.mux.HandleFunc("GET /v1/local/roots", s.listLocalRoots)
	s.mux.HandleFunc("POST /v1/local/roots", s.addLocalRoot)
	s.mux.HandleFunc("DELETE /v1/local/roots/{rootID}", s.removeLocalRoot)
}

func defaultLocalRootName(path string) string {
	if path == "" {
		return ""
	}
	base := filepath.Base(path)
	if base == "" || base == "." || base == string(filepath.Separator) {
		return path
	}
	return base
}

func localRootName(name, path string) string {
	if name = strings.TrimSpace(name); name != "" {
		return name
	}
	return defaultLocalRootName(path)
}

func sameLocalPath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func canonicalLocalRootDir(rawPath string) (string, error) {
	if strings.TrimSpace(rawPath) == "" || strings.ContainsRune(rawPath, 0) {
		return "", errors.New("path is required")
	}
	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		return "", fmt.Errorf("resolve path: %w", err)
	}
	canonicalPath, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return "", fmt.Errorf("resolve path: %w", err)
	}
	info, err := os.Stat(canonicalPath)
	if err != nil {
		return "", fmt.Errorf("stat path: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("path must be an existing directory")
	}
	return canonicalPath, nil
}

func (s *Server) validateLocalRootBoundary(canonicalPath string) error {
	stateInsideRoot, err := platform.PathInsideDir(canonicalPath, s.stateDir)
	if err != nil {
		return err
	}
	if stateInsideRoot {
		return errors.New("authorized root must not contain the GAM state directory")
	}
	rootInsideState, err := platform.PathInsideDir(s.stateDir, canonicalPath)
	if err != nil {
		return err
	}
	if rootInsideState {
		return errors.New("authorized root must not be inside the GAM state directory")
	}
	return nil
}

func (s *Server) defaultLocalRoot() v1.LocalRoot {
	path := s.local.Info().Workspace
	return v1.LocalRoot{
		ID:        "local",
		Name:      defaultLocalRootName(path),
		Path:      path,
		Default:   true,
		CreatedAt: s.localCreatedAt,
	}
}

func localRootMachineInfo(entry *localRootEntry) v1.Machine {
	return v1.Machine{
		ID:           entry.meta.ID,
		Name:         entry.meta.Name,
		Backend:      "local",
		State:        entry.local.Info().State,
		Workspace:    entry.meta.ID,
		LocalPath:    entry.meta.Path,
		Terminal:     true,
		Browser:      false,
		Desktop:      false,
		OS:           runtime.GOOS,
		Arch:         runtime.GOARCH,
		DefaultShell: DefaultShellForBackend("local"),
	}
}

func (s *Server) localTarget(id string) (*machine.Local, *machine.Operations, bool) {
	if id == "local" {
		if s.local == nil {
			return nil, nil, false
		}
		return s.local, s.ops, true
	}
	if !localRootID.MatchString(id) {
		return nil, nil, false
	}
	s.localRootsMu.RLock()
	entry := s.localRoots[id]
	s.localRootsMu.RUnlock()
	if entry == nil {
		return nil, nil, false
	}
	return entry.local, entry.ops, true
}

func (s *Server) localRootInfo(id string) (v1.Machine, bool) {
	s.localRootsMu.RLock()
	entry := s.localRoots[id]
	s.localRootsMu.RUnlock()
	if entry == nil {
		return v1.Machine{}, false
	}
	return localRootMachineInfo(entry), true
}

func (s *Server) sortedDynamicLocalRootsLocked() []*localRootEntry {
	entries := make([]*localRootEntry, 0, len(s.localRoots))
	for _, entry := range s.localRoots {
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].meta.CreatedAt.Equal(entries[j].meta.CreatedAt) {
			return entries[i].meta.CreatedAt.Before(entries[j].meta.CreatedAt)
		}
		return entries[i].meta.ID < entries[j].meta.ID
	})
	return entries
}

func (s *Server) persistedLocalRootMetasLocked() []v1.LocalRoot {
	entries := s.sortedDynamicLocalRootsLocked()
	roots := make([]v1.LocalRoot, 0, len(entries))
	for _, entry := range entries {
		roots = append(roots, entry.meta)
	}
	return roots
}

func (s *Server) localRootMachines() []v1.Machine {
	s.localRootsMu.RLock()
	entries := s.sortedDynamicLocalRootsLocked()
	s.localRootsMu.RUnlock()

	items := make([]v1.Machine, 0, 1+len(entries))
	items = append(items, s.localInfo())
	for _, entry := range entries {
		items = append(items, localRootMachineInfo(entry))
	}
	return items
}

func (s *Server) localRootsStorePath() string {
	return filepath.Join(s.stateDir, localRootsFileName)
}

func (s *Server) saveLocalRootsLocked(roots []v1.LocalRoot) error {
	if roots == nil {
		roots = []v1.LocalRoot{}
	}
	data, err := json.MarshalIndent(persistedLocalRoots{Version: 1, Roots: roots}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return platform.WritePrivateFile(s.localRootsStorePath(), data)
}

func (s *Server) openLocalRoot(meta v1.LocalRoot) (*localRootEntry, error) {
	local, err := machine.OpenLocal(meta.Path)
	if err != nil {
		return nil, err
	}
	opsDir := filepath.Join(s.stateDir, "roots", meta.ID, "ops")
	ops, err := machine.OpenOperations(machine.OperationConfig{
		Workspace:  meta.Path,
		StateDir:   opsDir,
		WorkerPath: s.workerPath,
	})
	if err != nil {
		return nil, errors.Join(err, local.Close())
	}
	return &localRootEntry{meta: meta, local: local, ops: ops}, nil
}

func (s *Server) newLocalRootIDLocked() (string, error) {
	for range 16 {
		var raw [8]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", err
		}
		id := "local-root-" + hex.EncodeToString(raw[:])
		if _, exists := s.localRoots[id]; !exists {
			return id, nil
		}
	}
	return "", errors.New("failed to allocate local root ID")
}

func (s *Server) loadLocalRoots() {
	if s.local == nil || s.stateDir == "" {
		return
	}
	path := s.localRootsStorePath()
	data, err := platform.ReadPrivateFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		log.Printf("GAM: ignore local roots store %s: %v", path, err)
		return
	}
	var stored persistedLocalRoots
	if err := json.Unmarshal(data, &stored); err != nil {
		log.Printf("GAM: parse local roots store %s: %v", path, err)
		return
	}
	seenPaths := []string{s.local.Info().Workspace}

	s.localRootsMu.Lock()
	defer s.localRootsMu.Unlock()
	if s.localRoots == nil {
		s.localRoots = make(map[string]*localRootEntry)
	}
	for _, saved := range stored.Roots {
		canonicalPath, loaded := s.restoreLocalRoot(saved, seenPaths)
		if loaded {
			seenPaths = append(seenPaths, canonicalPath)
		}
	}
}

func (s *Server) restoreLocalRoot(saved v1.LocalRoot, seenPaths []string) (string, bool) {
	if !localRootID.MatchString(saved.ID) {
		log.Printf("GAM: skip saved local root with invalid ID %q", saved.ID)
		return "", false
	}
	if _, exists := s.localRoots[saved.ID]; exists {
		log.Printf("GAM: skip duplicate saved local root ID %q", saved.ID)
		return "", false
	}
	canonicalPath, err := canonicalLocalRootDir(saved.Path)
	if err != nil {
		log.Printf("GAM: skip saved local root %q (%q): %v", saved.ID, saved.Path, err)
		return "", false
	}
	if err := s.validateLocalRootBoundary(canonicalPath); err != nil {
		log.Printf("GAM: skip saved local root %q (%q): %v", saved.ID, canonicalPath, err)
		return "", false
	}
	if duplicate := containsLocalPath(seenPaths, canonicalPath); duplicate {
		log.Printf("GAM: skip duplicate saved local root %q (%q)", saved.ID, canonicalPath)
		return "", false
	}

	name := strings.TrimSpace(saved.Name)
	if name == "" {
		name = defaultLocalRootName(canonicalPath)
	}
	createdAt := saved.CreatedAt.UTC()
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	meta := v1.LocalRoot{
		ID:        saved.ID,
		Name:      name,
		Path:      canonicalPath,
		Default:   false,
		CreatedAt: createdAt,
	}
	entry, err := s.openLocalRoot(meta)
	if err != nil {
		log.Printf("GAM: skip saved local root %q (%q): %v", saved.ID, canonicalPath, err)
		return "", false
	}
	s.localRoots[saved.ID] = entry
	return canonicalPath, true
}

func containsLocalPath(paths []string, candidate string) bool {
	for _, path := range paths {
		if sameLocalPath(path, candidate) {
			return true
		}
	}
	return false
}

func (s *Server) closeLocalRoots() error {
	s.localRootsMu.Lock()
	entries := make([]*localRootEntry, 0, len(s.localRoots))
	for _, entry := range s.localRoots {
		entries = append(entries, entry)
	}
	clear(s.localRoots)
	s.localRootsMu.Unlock()

	var closeErr error
	for _, entry := range entries {
		closeErr = errors.Join(closeErr, entry.local.Close())
	}
	return closeErr
}

func rejectLocalRootOrigin(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Origin") != "" {
		fail(w, http.StatusForbidden, "denied", errors.New("browser origins are not permitted"), nil)
		return true
	}
	return false
}

func (s *Server) listLocalRoots(w http.ResponseWriter, _ *http.Request) {
	if s.local == nil {
		respondError(w, errDisabled, nil)
		return
	}
	s.localRootsMu.RLock()
	entries := s.sortedDynamicLocalRootsLocked()
	s.localRootsMu.RUnlock()

	roots := make([]v1.LocalRoot, 0, 1+len(entries))
	roots = append(roots, s.defaultLocalRoot())
	for _, entry := range entries {
		roots = append(roots, entry.meta)
	}
	jsonResponse(w, http.StatusOK, v1.ListLocalRootsResponse{Roots: roots})
}

func (s *Server) addLocalRoot(w http.ResponseWriter, r *http.Request) {
	if rejectLocalRootOrigin(w, r) {
		return
	}
	if s.local == nil || s.stateDir == "" {
		respondError(w, errDisabled, nil)
		return
	}
	var req v1.AddLocalRootRequest
	if !readJSON(w, r, &req) {
		return
	}
	canonicalPath, err := canonicalLocalRootDir(req.Path)
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_path", err, nil)
		return
	}

	s.localRootsMu.Lock()
	if s.ctx != nil && s.ctx.Err() != nil {
		s.localRootsMu.Unlock()
		fail(w, http.StatusServiceUnavailable, "shutdown", errDuplexShutdown, nil)
		return
	}
	if existing, ok := s.existingLocalRootLocked(canonicalPath); ok {
		s.localRootsMu.Unlock()
		jsonResponse(w, http.StatusOK, existing)
		return
	}
	if err := s.validateLocalRootBoundary(canonicalPath); err != nil {
		s.localRootsMu.Unlock()
		fail(w, http.StatusBadRequest, "invalid_path", err, nil)
		return
	}
	id, err := s.newLocalRootIDLocked()
	if err != nil {
		s.localRootsMu.Unlock()
		fail(w, http.StatusInternalServerError, "operation_failed", err, nil)
		return
	}
	name := localRootName(req.Name, canonicalPath)
	meta := v1.LocalRoot{
		ID:        id,
		Name:      name,
		Path:      canonicalPath,
		Default:   false,
		CreatedAt: time.Now().UTC(),
	}
	entry, err := s.openLocalRoot(meta)
	if err != nil {
		s.localRootsMu.Unlock()
		fail(w, http.StatusBadRequest, "invalid_path", err, nil)
		return
	}
	if s.localRoots == nil {
		s.localRoots = make(map[string]*localRootEntry)
	}
	s.localRoots[id] = entry
	persisted := s.persistedLocalRootMetasLocked()
	if err := s.saveLocalRootsLocked(persisted); err != nil {
		delete(s.localRoots, id)
		s.localRootsMu.Unlock()
		if closeErr := entry.local.Close(); closeErr != nil {
			log.Printf("GAM: close failed local root %s: %v", id, closeErr)
		}
		fail(w, http.StatusInternalServerError, "operation_failed", err, nil)
		return
	}
	s.localRootsMu.Unlock()

	jsonResponse(w, http.StatusCreated, meta)
}

func (s *Server) existingLocalRootLocked(path string) (v1.LocalRoot, bool) {
	defaultRoot := s.defaultLocalRoot()
	if sameLocalPath(path, defaultRoot.Path) {
		return defaultRoot, true
	}
	for _, entry := range s.localRoots {
		if sameLocalPath(path, entry.meta.Path) {
			return entry.meta, true
		}
	}
	return v1.LocalRoot{}, false
}

func (s *Server) removeLocalRoot(w http.ResponseWriter, r *http.Request) {
	if rejectLocalRootOrigin(w, r) {
		return
	}
	if s.local == nil || s.stateDir == "" {
		respondError(w, errDisabled, nil)
		return
	}
	rootID := r.PathValue("rootID")
	if rootID == "local" {
		fail(w, http.StatusBadRequest, "invalid_request", errors.New("default local workspace cannot be removed"), nil)
		return
	}
	if !localRootID.MatchString(rootID) {
		respondError(w, errNotFound, nil)
		return
	}

	s.localRootsMu.Lock()
	entry, exists := s.localRoots[rootID]
	if !exists {
		s.localRootsMu.Unlock()
		respondError(w, errNotFound, nil)
		return
	}
	delete(s.localRoots, rootID)
	persisted := s.persistedLocalRootMetasLocked()
	if err := s.saveLocalRootsLocked(persisted); err != nil {
		s.localRoots[rootID] = entry
		s.localRootsMu.Unlock()
		fail(w, http.StatusInternalServerError, "operation_failed", err, nil)
		return
	}
	s.localRootsMu.Unlock()

	if err := entry.local.Close(); err != nil {
		log.Printf("GAM: close removed local root %s: %v", rootID, err)
	}
	w.WriteHeader(http.StatusNoContent)
}
