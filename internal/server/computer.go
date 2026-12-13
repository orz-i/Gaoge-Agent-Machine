package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"math"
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

type computerSession struct {
	info      v1.ComputerSession
	ctx       context.Context
	cancel    context.CancelFunc
	mu        sync.Mutex
	closeOnce sync.Once
	closeErr  error
	browser   browserController
	desktop   desktopController
	control   v1.DesktopControl
}

type browserScreencaster interface {
	StartScreencast(context.Context, int, int, int, func([]byte, int, int) error) error
}

// Optional capabilities preserve compatibility with existing browser adapters.
type browserEventSubscriber interface {
	CachedState() (string, string, string, uint64, bool, v1.BrowserViewport)
	SubscribeEvents(context.Context) (<-chan v1.BrowserGesture, <-chan struct{})
}

type browserActionExecutor interface {
	ExecuteAction(context.Context, v1.BrowserAction) (v1.BrowserActionResult, error)
}

type browserSnapshotter interface {
	Snapshot(context.Context) (v1.BrowserSnapshot, error)
}

type browserViewportResizer interface {
	ResizeViewport(context.Context, int, int) error
}

type browserManualInput interface {
	ManualMouseWithOptions(context.Context, string, float64, float64, string, float64, float64, int, []string) error
	ManualKeyWithOptions(context.Context, string, string, string, string, []string) error
	ManualPaste(context.Context, string) error
	ManualHistory(context.Context, string) error
}

type browserController interface {
	browserScreencaster
	Page(context.Context) (machine.BrowserPage, error)
	PageInfo(context.Context) (machine.BrowserPage, error)
	ControlOwner() string
	SetControlOwner(string) error
	Navigate(context.Context, string) error
	Click(context.Context, string) error
	Fill(context.Context, string, string) error
	ManualNavigate(context.Context, string) error
	ManualMouse(context.Context, string, float64, float64, string, float64, float64) error
	ManualKey(context.Context, string, string, string) error
	Screenshot(context.Context) ([]byte, error)
	Close() error
}

func randomComputerID() string {
	var data [16]byte
	rand.Read(data[:])
	return hex.EncodeToString(data[:])
}

func (c *computerSession) close() error {
	c.closeOnce.Do(func() {
		// Keep the resource transport live for graceful desktop close.
		// In-flight actions are bounded by their request deadline.
		c.mu.Lock()
		defer c.mu.Unlock()
		defer c.cancel()
		if c.browser != nil {
			c.closeErr = c.browser.Close()
		}
		if c.desktop != nil {
			c.closeErr = c.desktop.Close()
		}
	})
	return c.closeErr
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
	h("GET /v1/machines/{machine}/browsers/{session}/screencast", s.browserScreencast)
	h("POST /v1/machines/{machine}/desktops", s.openDesktop)
	h("GET /v1/machines/{machine}/desktops", s.listDesktops)
	h("DELETE /v1/machines/{machine}/desktops/{session}", s.closeDesktop)
	h("GET /v1/machines/{machine}/desktops/{session}/screenshot", s.desktopScreenshot)
	h("GET /v1/machines/{machine}/desktops/{session}/snapshot", s.desktopSnapshot)
	h("GET /v1/machines/{machine}/desktops/{session}/screencast", s.desktopScreencast)
	h("POST /v1/machines/{machine}/desktops/{session}/control", s.transferDesktop)
	h("POST /v1/machines/{machine}/desktops/{session}/actions", s.desktopAction)
}

func (s *Server) listBrowsers(w http.ResponseWriter, r *http.Request) {
	m, ok := s.getTarget(w, r)
	if !ok {
		return
	}
	candidates := make([]*computerSession, 0)
	s.computerMu.Lock()
	for _, c := range s.computers {
		if c.info.MachineID == m.ID && c.info.Kind == "browser" && c.browser != nil && c.ctx.Err() == nil {
			candidates = append(candidates, c)
		}
	}
	s.computerMu.Unlock()
	items := make([]v1.BrowserSession, 0, len(candidates))
	for _, c := range candidates {
		if c.ctx.Err() != nil {
			continue
		}
		item, err := browserSessionInfo(r.Context(), c)
		if err != nil {
			respondError(w, err, nil)
			return
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	jsonResponse(w, http.StatusOK, map[string]any{"browsers": items})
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
	c, err := s.lookupBrowser(r.Context(), r.PathValue("machine"), r.PathValue("session"))
	if err != nil {
		respondError(w, err, nil)
		return
	}
	if err = c.browser.SetControlOwner(req.Owner); err != nil {
		respondError(w, err, nil)
		return
	}
	info, err := browserSessionInfo(r.Context(), c)
	if err != nil {
		respondError(w, err, nil)
		return
	}
	jsonResponse(w, http.StatusOK, v1.BrowserControlResult{ID: info.ID, ControlOwner: info.ControlOwner, ControlEpoch: info.ControlEpoch, ObservationNeeded: info.ObservationNeeded})
}

func browserSessionInfo(ctx context.Context, c *computerSession) (v1.BrowserSession, error) {
	info := v1.BrowserSession{ComputerSession: c.info, ControlOwner: c.browser.ControlOwner(), ControlEpoch: 1, Viewport: v1.BrowserViewport{Width: 1280, Height: 800}}
	if events, ok := c.browser.(browserEventSubscriber); ok {
		info.URL, info.Title, info.ControlOwner, info.ControlEpoch, info.ObservationNeeded, info.Viewport = events.CachedState()
		return info, nil
	}
	page, err := c.browser.PageInfo(ctx)
	info.URL, info.Title = page.URL, page.Title
	return info, err
}

// openComputer serializes resource admission with service shutdown and
// Machine stop/remove. Only live session handles, not execution state, reside
// in this map. A short startup limit and maximum lifetime bound resource use.
func (s *Server) openComputer(r *http.Request, m v1.Machine, kind string, opts v1.DesktopCreate) (*computerSession, error) {
	s.computerMu.Lock()
	defer s.computerMu.Unlock()
	if s.ctx.Err() != nil {
		return nil, s.ctx.Err()
	}
	if len(s.computers) >= maxComputerSessions {
		return nil, errors.New("computer session limit reached")
	}
	for _, c := range s.computers {
		if c.info.MachineID == m.ID && c.info.Kind == kind {
			return nil, errors.New("machine already has this computer session")
		}
	}
	ctx, cancel := context.WithTimeout(s.ctx, computerLifetime)
	deadline, _ := ctx.Deadline()
	c := &computerSession{info: v1.ComputerSession{ID: randomComputerID(), MachineID: m.ID, Kind: kind, ExpiresAt: deadline.UTC().Format(time.RFC3339)}, ctx: ctx, cancel: cancel}
	stopReq := context.AfterFunc(r.Context(), cancel)
	timer := time.AfterFunc(computerStartTimeout, cancel)
	err := s.startComputer(c, m, opts)
	timer.Stop()
	stopReq()
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, errors.Join(err, c.close())
	}
	s.computers[c.info.ID] = c
	context.AfterFunc(ctx, func() {
		s.computerMu.Lock()
		defer s.computerMu.Unlock()
		if s.computers[c.info.ID] == c {
			delete(s.computers, c.info.ID)
			if err := c.close(); err != nil {
				log.Printf("GAM: close expired computer session: %v", err)
			}
		}
	})
	return c, nil
}

func (s *Server) startComputer(c *computerSession, m v1.Machine, opts v1.DesktopCreate) error {
	var err error
	switch c.info.Kind {
	case "browser":
		if m.Backend != "local" || s.browserExecutable == "" {
			return errDisabled
		}
		c.browser, err = s.newBrowser(c.ctx, s.browserExecutable)
	case "desktop":
		err = s.startDesktop(c, m, opts)
	}
	return err
}

func (s *Server) closeComputersLocked(mid string) error {
	var err error
	for id, c := range s.computers {
		if mid == "" || c.info.MachineID == mid {
			delete(s.computers, id)
			err = errors.Join(err, c.close())
		}
	}
	return err
}

func (s *Server) closeComputers() error {
	s.computerMu.Lock()
	defer s.computerMu.Unlock()
	return s.closeComputersLocked("")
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
	c, err := s.openComputer(r, m, "browser", v1.DesktopCreate{})
	if err != nil {
		respondError(w, err, nil)
		return
	}
	initialized := false
	defer func() {
		if initialized {
			return
		}
		s.computerMu.Lock()
		delete(s.computers, c.info.ID)
		s.computerMu.Unlock()
		if err := c.close(); err != nil {
			log.Printf("GAM: close browser after initialization failure: %v", err)
		}
	}()
	ctx, cancel := context.WithTimeout(r.Context(), computerActionTimeout)
	defer cancel()
	if err := initializeBrowser(ctx, c.browser, req, width, height); err != nil {
		respondError(w, err, nil)
		return
	}
	info, err := browserSessionInfo(ctx, c)
	if err != nil {
		respondError(w, err, nil)
		return
	}
	initialized = true
	jsonResponse(w, http.StatusCreated, info)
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

func initializeBrowser(ctx context.Context, browser browserController, req v1.BrowserOpenRequest, width, height int) error {
	if resizer, ok := browser.(browserViewportResizer); ok {
		if err := resizer.ResizeViewport(ctx, width, height); err != nil {
			return err
		}
	} else if req.Width != 0 || req.Height != 0 {
		return errDisabled
	}
	if req.URL != "" {
		return browser.Navigate(ctx, req.URL)
	}
	return nil
}

func (s *Server) openDesktop(w http.ResponseWriter, r *http.Request) {
	m, ok := s.getTarget(w, r)
	if !ok {
		return
	}
	if !m.Desktop {
		respondError(w, errDisabled, nil)
		return
	}
	var opts v1.DesktopCreate
	if !readJSONBody(w, r, &opts, true) {
		return
	}
	c, err := s.openComputer(r, m, "desktop", opts)
	if err != nil {
		respondError(w, err, nil)
		return
	}
	jsonResponse(w, 201, desktopSessionInfo(c))
}

func (s *Server) withComputer(w http.ResponseWriter, r *http.Request, kind string, action func(context.Context, *computerSession) error) {
	m, ok := s.getTarget(w, r)
	if !ok {
		return
	}
	s.computerMu.Lock()
	c := s.computers[r.PathValue("session")]
	s.computerMu.Unlock()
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
	m, ok := s.getTarget(w, r)
	if !ok {
		return
	}
	s.computerMu.Lock()
	defer s.computerMu.Unlock()
	c := s.computers[r.PathValue("session")]
	if c == nil || c.info.MachineID != m.ID || c.info.Kind != kind {
		respondError(w, errNotFound, nil)
		return
	}
	delete(s.computers, c.info.ID)
	if err := c.close(); err != nil {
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
		jsonResponse(w, 200, v1.BrowserPage{URL: page.URL, Title: page.Title, Text: page.Text})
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
		if engine, ok := c.browser.(browserActionExecutor); ok {
			result, err := engine.ExecuteAction(ctx, req)
			if err != nil {
				return err
			}
			jsonResponse(w, http.StatusOK, result)
			return nil
		}
		var err error
		switch req.Kind {
		case "navigate":
			err = c.browser.Navigate(ctx, req.URL)
		case "click", "fill":
			if req.Selector == "" || len(req.Selector) > 1024 || len(req.Value) > 64<<10 {
				return errors.New("invalid browser action")
			}
			if req.Kind == "click" {
				err = c.browser.Click(ctx, req.Selector)
			} else {
				err = c.browser.Fill(ctx, req.Selector, req.Value)
			}
		default:
			return errors.New("unsupported browser action")
		}
		if err != nil {
			return err
		}
		info, err := browserSessionInfo(ctx, c)
		if err != nil {
			return err
		}
		jsonResponse(w, http.StatusOK, v1.BrowserActionResult{OK: true, URL: info.URL, Title: info.Title, ControlOwner: info.ControlOwner, ControlEpoch: info.ControlEpoch, ObservationNeeded: info.ObservationNeeded, Viewport: info.Viewport})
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
		browser, ok := c.browser.(browserSnapshotter)
		if !ok {
			return errDisabled
		}
		snapshot, err := browser.Snapshot(ctx)
		if err != nil {
			return err
		}
		jsonResponse(w, http.StatusOK, snapshot)
		return nil
	})
}

func sendScreenshot(w http.ResponseWriter, data []byte) error {
	if len(data) == 0 || len(data) > 16<<20 {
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

func (s *Server) desktopScreenshot(w http.ResponseWriter, r *http.Request) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_request", err, nil)
		return
	}
	opts, err := parseDesktopScreenshotOptions(values)
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_request", err, nil)
		return
	}
	s.withDesktop(w, r, func(ctx context.Context, c *computerSession) error {
		if host, ok := c.desktop.(desktopOptionsScreenshotter); ok {
			result, err := host.ScreenshotWithOptions(ctx, opts)
			if err != nil {
				return err
			}
			setDesktopScreenshotResultHeaders(w, result)
			return sendScreenshot(w, result.PNG)
		}
		if opts.MaxWidth != 0 || opts.MaxHeight != 0 || opts.Region != nil {
			return errDisabled
		}
		if host, ok := c.desktop.(desktopDisplayScreenshotter); ok {
			data, width, height, id, err := host.ScreenshotDisplay(ctx, opts.DisplayID)
			if err != nil {
				return err
			}
			setDesktopScreenshotHeaders(w, width, height, id)
			return sendScreenshot(w, data)
		}
		data, err := c.desktop.Screenshot(ctx)
		if err != nil {
			return err
		}
		return sendScreenshot(w, data)
	})
}

func (s *Server) transferDesktop(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode  string `json:"mode"`
		Owner string `json:"owner"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Owner != "" {
		if req.Mode != "" && req.Owner != req.Mode {
			respondError(w, errors.New("desktop owner and mode must agree"), nil)
			return
		}
		req.Mode = req.Owner
	}
	if req.Mode != "manual" && req.Mode != "agent" {
		respondError(w, errors.New("controller mode must be manual or agent"), nil)
		return
	}
	s.withDesktop(w, r, func(ctx context.Context, c *computerSession) error {
		if host, ok := c.desktop.(desktopOwnerController); ok {
			if err := host.SetControlOwner(req.Mode); err != nil {
				return err
			}
			info := desktopSessionInfo(c)
			jsonResponse(w, 200, v1.DesktopControlResult{ID: info.ID, Mode: req.Mode, Token: info.Control.Token, ControlOwner: info.ControlOwner, ControlEpoch: info.ControlEpoch, ObservationNeeded: info.ObservationNeeded})
			return nil
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		c.control = v1.DesktopControl{Mode: req.Mode, Token: randomComputerID()}
		jsonResponse(w, 200, c.control)
		return nil
	})
}

func (s *Server) desktopAction(w http.ResponseWriter, r *http.Request) {
	var req v1.DesktopAction
	if !readJSON(w, r, &req) {
		return
	}
	s.withDesktop(w, r, func(ctx context.Context, c *computerSession) error {
		if host, ok := c.desktop.(desktopActionExecutor); ok {
			result, err := host.ExecuteAction(ctx, req)
			if err != nil {
				return err
			}
			jsonResponse(w, http.StatusOK, result)
			return nil
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		if req.ControlToken == "" || req.ControlToken != c.control.Token {
			return errDenied
		}
		var err error
		switch req.Kind {
		case "click":
			if math.IsNaN(req.X) || math.IsInf(req.X, 0) || math.IsNaN(req.Y) || math.IsInf(req.Y, 0) {
				return errors.New("desktop click coordinates must be finite")
			}
			err = c.desktop.Click(ctx, int(math.Round(req.X)), int(math.Round(req.Y)))
		case "type":
			err = c.desktop.Type(ctx, req.Text)
		case "key":
			err = c.desktop.Key(ctx, req.Key)
		default:
			return errors.New("unsupported desktop action")
		}
		if err != nil {
			return err
		}
		w.WriteHeader(204)
		return nil
	})
}
