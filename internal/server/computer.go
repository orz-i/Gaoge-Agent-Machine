package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

const (
	computerLifetime      = 30 * time.Minute
	computerStartTimeout  = 30 * time.Second
	computerActionTimeout = 20 * time.Second
	maxComputerSessions   = 8
)

var (
	errComputerLimit  = errors.New("computer session limit reached")
	errComputerExists = errors.New("machine already has this computer session")
)

type computerSession struct {
	info        v1.ComputerSession
	ctx         context.Context
	cancel      context.CancelFunc
	mu          sync.Mutex
	closeOnce   sync.Once
	closeErr    error
	browser     browserSurface
	strict      *machine.StrictDesktopSession
	grant       desktopGrant
	mobile      *machine.StrictMobileSession
	mobileGrant mobileGrant
}

// Live surfaces publish owner changes to every viewer, including the sender.
type liveControl[G any] interface {
	ControlOwner() string
	SetControlOwner(string) error
	SubscribeEvents(context.Context) (<-chan G, <-chan struct{})
}

type browserSurface interface {
	liveControl[v1.BrowserGesture]
	CachedState() (string, string, string, uint64, bool, v1.BrowserViewport)
	Page(context.Context) (v1.BrowserPage, error)
	Snapshot(context.Context) (v1.BrowserSnapshot, error)
	Screenshot(context.Context) ([]byte, error)
	StartScreencast(context.Context, int, int, int, func([]byte, int, int) error) error
	Navigate(context.Context, string) error
	ExecuteAction(context.Context, v1.BrowserAction) (v1.BrowserActionResult, error)
	ResizeViewport(context.Context, int, int) error
	ManualNavigate(context.Context, string) error
	ManualMouseWithOptions(context.Context, string, float64, float64, string, float64, float64, int, []string) error
	ManualKeyWithOptions(context.Context, string, string, string, string, []string) error
	ManualPaste(context.Context, string) error
	ManualHistory(context.Context, string) error
	Close() error
}

var _ browserSurface = (*machine.Browser)(nil)

func randomComputerID() string {
	var data [16]byte
	rand.Read(data[:])
	return hex.EncodeToString(data[:])
}

func (c *computerSession) close() error {
	c.closeOnce.Do(func() {
		defer c.cancel()
		if c.browser != nil {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.closeErr = c.browser.Close()
		}
		if c.strict != nil {
			c.closeErr = c.strict.Close()
		}
		if c.mobile != nil {
			c.closeErr = c.mobile.Close()
		}
	})
	return c.closeErr
}

func (c *computerSession) done() <-chan struct{} {
	switch {
	case c.strict != nil:
		return c.strict.Done()
	case c.mobile != nil:
		return c.mobile.Done()
	default:
		return nil
	}
}

func (s *Server) computerRoutes() {
	h := s.mux.HandleFunc
	h("POST /v1/machines/{machine}/browsers", s.openBrowser)
	h("GET /v1/machines/{machine}/browsers", s.listBrowsers)
	h("DELETE /v1/machines/{machine}/browsers/{session}", s.closeBrowser)
	h("GET /v1/machines/{machine}/browsers/{session}/page", s.browserPage)
	h("GET /v1/machines/{machine}/browsers/{session}/snapshot", s.browserSnapshot)
	h("GET /v1/machines/{machine}/browsers/{session}/screenshot", s.browserScreenshot)
	h("POST /v1/machines/{machine}/browsers/{session}/actions", s.browserAction)
	h("POST /v1/machines/{machine}/browsers/{session}/control", s.browserControl)
	h("GET /v1/machines/{machine}/browsers/{session}/screencast", s.computerScreencast("browser"))
	h("POST /v1/machines/{machine}/desktops/strict", s.openStrictDesktop)
	h("GET /v1/machines/{machine}/desktops", s.listDesktops)
	h("DELETE /v1/machines/{machine}/desktops/{session}", s.closeDesktop)
	h("GET /v1/machines/{machine}/desktops/{session}/screenshot", s.desktopOperation((*desktopRequest).screenshot))
	h("GET /v1/machines/{machine}/desktops/{session}/snapshot", s.desktopOperation((*desktopRequest).snapshot))
	h("POST /v1/machines/{machine}/desktops/{session}/control", s.desktopOperation((*desktopRequest).transfer))
	h("POST /v1/machines/{machine}/desktops/{session}/actions", s.desktopOperation((*desktopRequest).action))
	h("GET /v1/machines/{machine}/mobiles", s.listMobiles)
	h("POST /v1/machines/{machine}/mobiles/strict", s.openStrictMobile)
	h("DELETE /v1/machines/{machine}/mobiles/{session}", s.closeMobile)
	h("GET /v1/machines/{machine}/mobiles/{session}/screenshot", s.mobileOperation((*mobileRequest).screenshot))
	h("GET /v1/machines/{machine}/mobiles/{session}/snapshot", s.mobileOperation((*mobileRequest).snapshot))
	h("POST /v1/machines/{machine}/mobiles/{session}/actions", s.mobileOperation((*mobileRequest).action))
	h("POST /v1/machines/{machine}/mobiles/{session}/control", s.mobileOperation((*mobileRequest).transfer))
}

func (s *Server) computerSessions(machineID, kind string) []*computerSession {
	s.computerMu.Lock()
	defer s.computerMu.Unlock()
	var candidates []*computerSession
	for _, c := range s.computers {
		if c.info.MachineID == machineID && c.info.Kind == kind && c.live() {
			candidates = append(candidates, c)
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].info.ID < candidates[j].info.ID })
	return candidates
}

func (s *Server) computerByID(id string) *computerSession {
	s.computerMu.Lock()
	defer s.computerMu.Unlock()
	return s.computers[id]
}

func (s *Server) listBrowsers(w http.ResponseWriter, r *http.Request) {
	m, ok := s.getTarget(w, r)
	if !ok {
		return
	}
	candidates := s.computerSessions(m.ID, "browser")
	items := make([]v1.BrowserSession, 0, len(candidates))
	for _, c := range candidates {
		if c.browser != nil && c.ctx.Err() == nil {
			items = append(items, browserSessionInfo(c))
		}
	}
	jsonResponse(w, http.StatusOK, map[string]any{"browsers": items})
}

func (c *computerSession) live() bool {
	return c.ctx.Err() == nil && (c.strict == nil || c.strict.Cause() == nil) && (c.mobile == nil || c.mobile.Cause() == nil)
}

func (s *Server) lookupComputer(ctx context.Context, machineID, sessionID, kind string) (*computerSession, error) {
	if kind == "browser" {
		m, err := s.target(ctx, machineID)
		if err != nil {
			return nil, err
		}
		if m.ID != "local" {
			return nil, errDisabled
		}
	}
	c, err := s.indexedComputer(machineID, sessionID, kind)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (s *Server) indexedComputer(machineID, sessionID, kind string) (*computerSession, error) {
	c := s.computerByID(sessionID)
	if c == nil || c.info.ID != sessionID || c.info.MachineID != machineID || c.info.Kind != kind || !c.live() {
		return nil, errNotFound
	}
	if (kind == "desktop" && c.strict == nil) || (kind == "browser" && c.browser == nil) || (kind == "mobile" && c.mobile == nil) {
		return nil, errNotFound
	}
	return c, nil
}

func (s *Server) browserControl(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Owner string `json:"owner"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Owner != "agent" && req.Owner != "manual" {
		respondError(w, errors.New("browser owner must be agent or manual"), nil)
		return
	}
	c, err := s.lookupComputer(r.Context(), r.PathValue("machine"), r.PathValue("session"), "browser")
	if err != nil {
		respondError(w, err, nil)
		return
	}
	if err = c.browser.SetControlOwner(req.Owner); err != nil {
		respondError(w, err, nil)
		return
	}
	info := browserSessionInfo(c)
	jsonResponse(w, http.StatusOK, v1.BrowserControlResult{ID: info.ID, ControlOwner: info.ControlOwner, ControlEpoch: info.ControlEpoch, ObservationNeeded: info.ObservationNeeded})
}

func browserSessionInfo(c *computerSession) v1.BrowserSession {
	info := v1.BrowserSession{ComputerSession: c.info}
	info.URL, info.Title, info.ControlOwner, info.ControlEpoch, info.ObservationNeeded, info.Viewport = c.browser.CachedState()
	return info
}

func (s *Server) checkComputerLimit(mid, kind string) error {
	s.computerMu.Lock()
	defer s.computerMu.Unlock()
	if len(s.computers) >= maxComputerSessions {
		return errComputerLimit
	}
	for _, c := range s.computers {
		if c.info.MachineID == mid && c.info.Kind == kind {
			return errComputerExists
		}
	}
	return nil
}

// Serialize admission through registration with shutdown and Machine changes.
// Hold the index lock only for map access so existing owners can interrupt
// input even while another desktop or browser is starting or closing.
func (s *Server) openComputer(r *http.Request, mid, kind string, start func(*computerSession) error) (*computerSession, error) {
	s.computerAdmission.Lock()
	defer s.computerAdmission.Unlock()
	if err := errors.Join(s.ctx.Err(), r.Context().Err()); err != nil {
		return nil, err
	}
	if err := s.checkComputerLimit(mid, kind); err != nil {
		return nil, err
	}
	// The public expiry is in whole seconds. Stop accepting input at that
	// same instant, including on guests that use the parent lifetime directly.
	deadline := time.Now().Add(computerLifetime)
	if isStrictKind(kind) {
		deadline = deadline.Truncate(time.Second)
	}
	ctx, cancel := context.WithDeadline(s.ctx, deadline)
	c := &computerSession{info: v1.ComputerSession{ID: randomComputerID(), MachineID: mid, Kind: kind, ExpiresAt: deadline.UTC().Format(time.RFC3339)}, ctx: ctx, cancel: cancel}
	stopReq := context.AfterFunc(r.Context(), cancel)
	timer := time.AfterFunc(computerStartTimeout, cancel)
	err := start(c)
	startedInTime := timer.Stop()
	if !stopReq() || !startedInTime {
		cancel()
	}
	err = errors.Join(err, ctx.Err(), r.Context().Err())
	if err == nil && !c.live() {
		err = evidenceLostError(kind)
	}
	if err != nil {
		// The adapter may have already rolled back before handing us a session.
		s.recordComputerRollback(err)
		cleanup := c.close()
		s.recordComputerCloseError(cleanup)
		return nil, errors.Join(err, cleanup)
	}
	s.computerMu.Lock()
	s.computers[c.info.ID] = c
	s.computerMu.Unlock()
	if isStrictKind(kind) {
		s.trackDesktop(c)
	}
	context.AfterFunc(ctx, func() { s.retireComputer(c) })
	return c, nil
}

func isStrictKind(kind string) bool { return kind == "desktop" || kind == "mobile" }

func evidenceLostError(kind string) error {
	if kind == "mobile" {
		return machine.ErrMobileEvidenceLost
	}
	return machine.ErrDesktopEvidenceLost
}

func (s *Server) recordComputerRollback(err error) {
	var desktop *machine.DesktopCleanupError
	var mobile *machine.MobileCleanupError
	if errors.As(err, &desktop) {
		s.recordComputerCloseError(desktop)
	} else if errors.As(err, &mobile) {
		s.recordComputerCloseError(mobile)
	}
}

func (s *Server) retireComputer(c *computerSession) {
	s.computerAdmission.Lock()
	defer s.computerAdmission.Unlock()
	if s.computerByID(c.info.ID) == c {
		s.recordComputerCloseError(s.closeComputerLocked(c))
	}
}

func (s *Server) closeComputerLocked(c *computerSession) error {
	s.computerMu.Lock()
	if s.computers[c.info.ID] == c {
		delete(s.computers, c.info.ID)
	}
	s.computerMu.Unlock()
	// Expiry, shutdown or Machine teardown may have already closed this
	// exact session. The original Close result still belongs to its caller.
	return c.close()
}

// Under computerAdmission, keep the first teardown failure for Close without
// retaining an unbounded history of errors from terminated sessions.
func (s *Server) recordComputerCloseError(err error) {
	if err != nil && s.computerCloseErr == nil {
		s.computerCloseErr = err
		log.Print("GAM: failed to release computer session resources")
	}
}

func (s *Server) closeComputersLocked(mid string) error {
	var closing []*computerSession
	s.computerMu.Lock()
	for id, c := range s.computers {
		if mid == "" || c.info.MachineID == mid {
			delete(s.computers, id)
			closing = append(closing, c)
		}
	}
	s.computerMu.Unlock()
	var err error
	for _, c := range closing {
		err = errors.Join(err, c.close())
	}
	return err
}

func (s *Server) closeComputers() error {
	s.computerAdmission.Lock()
	defer s.computerAdmission.Unlock()
	return errors.Join(s.computerCloseErr, s.closeComputersLocked(""))
}

func (s *Server) openBrowser(w http.ResponseWriter, r *http.Request) {
	m, ok := s.getTarget(w, r)
	if !ok {
		return
	}
	if !m.Browser {
		respondError(w, errDisabled, nil)
		return
	}
	var req v1.BrowserOpenRequest
	if !readJSONBody(w, r, &req, true) {
		return
	}
	if req.URL != "" {
		if err := s.validateBrowserNavigation(r.Context(), req.URL); err != nil {
			respondError(w, err, nil)
			return
		}
	}
	width, height, err := browserOpenBounds(req)
	if err != nil {
		respondError(w, err, nil)
		return
	}
	c, err := s.openComputer(r, m.ID, "browser", func(c *computerSession) error {
		if m.ID != "local" || s.browserExecutable == "" {
			return errDisabled
		}
		browser, err := s.newBrowser(c.ctx, s.browserExecutable)
		if err != nil {
			return err
		}
		c.browser = browser
		return nil
	})
	if err != nil {
		respondError(w, err, nil)
		return
	}
	initialized := false
	defer func() {
		if initialized {
			return
		}
		s.retireComputer(c)
	}()
	ctx, cancel := context.WithTimeout(r.Context(), computerActionTimeout)
	defer cancel()
	if err := initializeBrowser(ctx, c.browser, req, width, height); err != nil {
		respondError(w, err, nil)
		return
	}
	initialized = true
	jsonResponse(w, http.StatusCreated, browserSessionInfo(c))
}

func browserOpenBounds(req v1.BrowserOpenRequest) (int, int, error) {
	w, h := req.Width, req.Height
	if w == 0 {
		w = 1280
	}
	if h == 0 {
		h = 800
	}
	if w < 320 || w > 2560 || h < 240 || h > 1600 {
		return 0, 0, errors.New("browser viewport must be 320..2560 wide and 240..1600 high")
	}
	return w, h, nil
}

func initializeBrowser(ctx context.Context, browser browserSurface, req v1.BrowserOpenRequest, width, height int) error {
	if err := browser.ResizeViewport(ctx, width, height); err != nil {
		return err
	}
	if req.URL != "" {
		return browser.Navigate(ctx, req.URL)
	}
	return nil
}

func (s *Server) withComputer(w http.ResponseWriter, r *http.Request, kind string, action func(context.Context, *computerSession) error) {
	m, ok := s.getTarget(w, r)
	if !ok {
		return
	}
	c := s.computerByID(r.PathValue("session"))
	if c == nil || c.info.MachineID != m.ID || c.info.Kind != kind {
		respondError(w, errNotFound, nil)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), computerActionTimeout)
	defer cancel()
	stop := context.AfterFunc(c.ctx, cancel)
	defer stop()
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil || c.ctx.Err() != nil {
		respondError(w, errNotFound, nil)
		return
	}
	if err := action(ctx, c); err != nil {
		respondError(w, err, nil)
	}
}

func (s *Server) closeComputer(w http.ResponseWriter, r *http.Request, kind string) {
	strict := isStrictKind(kind)
	if strict {
		if err := desktopReadRequest(r, ""); err != nil || r.URL.RawQuery != "" {
			desktopFailure(w, errDesktopRequest)
			return
		}
	} else {
		if _, ok := s.getTarget(w, r); !ok {
			return
		}
	}
	id := r.PathValue("session")
	c := s.computerByID(id)
	if c == nil || c.info.ID != id || c.info.MachineID != r.PathValue("machine") || c.info.Kind != kind {
		respondError(w, errNotFound, nil)
		return
	}
	if strict {
		// Revoke this session before waiting behind unrelated startups.
		c.cancel()
	}
	s.computerAdmission.Lock()
	err := s.closeComputerLocked(c)
	if strict {
		s.recordComputerCloseError(err)
	}
	s.computerAdmission.Unlock()
	if err != nil {
		if strict {
			desktopFailure(w, errors.Join(machine.ErrDesktopOutcomeUnknown, err))
			return
		}
		respondError(w, err, nil)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) closeBrowser(w http.ResponseWriter, r *http.Request) {
	s.closeComputer(w, r, "browser")
}

func (s *Server) closeDesktop(w http.ResponseWriter, r *http.Request) {
	s.closeComputer(w, r, "desktop")
}

func (s *Server) browserPage(w http.ResponseWriter, r *http.Request) {
	s.withComputer(w, r, "browser", func(ctx context.Context, c *computerSession) error {
		page, err := c.browser.Page(ctx)
		if err != nil {
			return err
		}
		if len(page.Text) > 1<<20 {
			return errors.New("page text exceeds limit")
		}
		jsonResponse(w, 200, page)
		return nil
	})
}

// This validates explicitly requested navigation targets, not a network
// sandbox or subresource filter. Run trusted pages in a fresh browser profile.
func browserOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("browser URL must use HTTP(S) without credentials")
	}
	return strings.ToLower(u.Scheme + "://" + u.Host), nil
}

func (s *Server) browserAction(w http.ResponseWriter, r *http.Request) {
	var req v1.BrowserAction
	if !readJSON(w, r, &req) {
		return
	}
	s.withComputer(w, r, "browser", func(ctx context.Context, c *computerSession) error {
		if req.Kind == "navigate" {
			if err := s.validateBrowserNavigation(ctx, req.URL); err != nil {
				return err
			}
		}
		result, err := c.browser.ExecuteAction(ctx, req)
		if err != nil {
			return err
		}
		jsonResponse(w, http.StatusOK, result)
		return nil
	})
}

func (s *Server) validateBrowserNavigation(ctx context.Context, raw string) error {
	if err := machine.ValidateBrowserNavigationURL(ctx, raw, s.browserOrigins); err != nil {
		if errors.Is(err, machine.ErrNavigationDenied) {
			return errors.Join(errDenied, err)
		}
		return err
	}
	return nil
}

func (s *Server) browserSnapshot(w http.ResponseWriter, r *http.Request) {
	s.withComputer(w, r, "browser", func(ctx context.Context, c *computerSession) error {
		snapshot, err := c.browser.Snapshot(ctx)
		if err != nil {
			return err
		}
		jsonResponse(w, http.StatusOK, snapshot)
		return nil
	})
}

func sendScreenshot(w http.ResponseWriter, data []byte) error {
	if len(data) == 0 || len(data) > v1.MaxScreenshotBytes {
		return errors.New("screenshot exceeds size limit or is empty")
	}
	if err := setWriteDeadline(w, 10*time.Second); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "image/png")
	if _, err := w.Write(data); err != nil {
		// Write committed the response; withComputer must not append JSON.
		log.Printf("GAM: write screenshot response: %v", err)
	}
	return nil
}

func (s *Server) browserScreenshot(w http.ResponseWriter, r *http.Request) {
	s.withComputer(w, r, "browser", func(ctx context.Context, c *computerSession) error {
		data, err := c.browser.Screenshot(ctx)
		if err != nil {
			return err
		}
		return sendScreenshot(w, data)
	})
}
