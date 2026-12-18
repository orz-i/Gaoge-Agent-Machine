package client

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"image/png"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/mobileauth"
)

// ErrMobileOutcomeUnknown means a mobile mutation may have taken effect.
// Inspect state before proceeding. Never replay the request on this error.
var ErrMobileOutcomeUnknown = ErrDesktopOutcomeUnknown

// StrictMobile is the handle to one verified mobile binding. It is safe for
// concurrent use and never supplies a missing lease or observation value.
type StrictMobile struct {
	state *mobileState
}

type mobileState struct {
	client  *Client
	path    string
	expires time.Time
	request v1.MobileStrictCreate

	mu          sync.Mutex
	session     v1.MobileSession
	observation mobileObservation
	seen        map[string]bool
	tokens      map[string]bool
	busy        bool
	uncertain   bool
	refreshErr  error
	closed      bool
}

type mobileObservation struct {
	id       string
	frame    bool
	elements map[string]v1.MobileUIElement
}

func mobilePath(mid, id string) string { return mp(mid) + "/mobiles/" + segment(id) }

func mobileStrictPath(mid string) string { return mp(mid) + "/mobiles/strict" }

// DiscoverMobiles retrieves negotiated capabilities and redacted sessions on
// one machine. A leaked control token is a malformed listing, never a token
// that the SDK will retain or use.
func (c *Client) DiscoverMobiles(ctx context.Context, mid string) (v1.MobileDiscovery, error) {
	if !desktopMachineID.MatchString(mid) {
		return v1.MobileDiscovery{}, errors.New("invalid mobile machine ID")
	}
	data, _, err := c.exchangeDesktop(ctx, desktopRequest{
		method: http.MethodGet, path: mp(mid) + "/mobiles?include=capabilities", wantStatus: http.StatusOK,
	})
	if err != nil {
		return v1.MobileDiscovery{}, err
	}
	var discovery v1.MobileDiscovery
	if err := v1.DecodeMobileJSON(data, &discovery); err != nil {
		return v1.MobileDiscovery{}, err
	}
	seen := make(map[string]bool, len(discovery.Mobiles))
	for _, session := range discovery.Mobiles {
		if session.MachineID != mid || session.Kind != "mobile" || session.ID == "" || seen[session.ID] || session.Control.Token != "" {
			return v1.MobileDiscovery{}, errors.New("invalid listed mobile identity")
		}
		seen[session.ID] = true
	}
	if err := discovery.Validate(); err != nil {
		return v1.MobileDiscovery{}, err
	}
	return discovery, nil
}

// OpenStrictMobile discovers and matches a single candidate immediately
// before POST /strict. Only a complete, matching 201 yields a usable handle.
// On ErrMobileOutcomeUnknown use DiscoverMobiles to inspect the machine.
func (c *Client) OpenStrictMobile(ctx context.Context, mid string, req v1.MobileStrictCreate) (*StrictMobile, v1.MobileSession, error) {
	if err := req.Validate(); err != nil {
		return nil, v1.MobileSession{}, err
	}
	req.Require = cloneMobileProfile(req.Require)
	discovery, err := c.DiscoverMobiles(ctx, mid)
	if err != nil {
		return nil, v1.MobileSession{}, err
	}
	if err := discovery.Match(req); err != nil {
		return nil, v1.MobileSession{}, err
	}
	var session v1.MobileSession
	if err := c.postDesktop(ctx, mobileStrictPath(mid), req, "", http.StatusCreated, &session); err != nil {
		return nil, v1.MobileSession{}, err
	}
	if err := validateCreatedMobile(mid, req, discovery, session); err != nil {
		return nil, v1.MobileSession{}, desktopUnknown(err)
	}
	expires, err := v1.ParseDesktopExpiry(session.ExpiresAt)
	if err != nil {
		return nil, v1.MobileSession{}, desktopUnknown(err)
	}
	state := &mobileState{
		client: c, path: mobilePath(mid, session.ID), expires: expires,
		request: req, session: cloneMobileSession(session), seen: make(map[string]bool),
		tokens: map[string]bool{session.Control.Token: true},
	}
	return &StrictMobile{state: state}, session, nil
}

func validateCreatedMobile(mid string, req v1.MobileStrictCreate, discovery v1.MobileDiscovery, session v1.MobileSession) error {
	if err := req.ValidateSession(session, mid, time.Now()); err != nil {
		return err
	}
	if err := discovery.ValidateBound(req, session); err != nil {
		return err
	}
	for _, existing := range discovery.Mobiles {
		if existing.ID == session.ID {
			return errors.New("mobile creation returned an existing session")
		}
	}
	return nil
}

// Session returns a copy of the verified session with its control token
// removed. Nested slices and the bound profile are copied before returning.
func (h *StrictMobile) Session() v1.MobileSession {
	d := h.state
	d.mu.Lock()
	defer d.mu.Unlock()
	return redactedMobileSession(d.session)
}

func (d *mobileState) readyLocked() error {
	switch {
	case d.closed:
		return errors.New("mobile closed")
	case d.uncertain:
		return desktopUnknown(errors.New("mobile control state unknown"))
	case d.refreshErr != nil:
		return d.refreshErr
	case d.busy:
		return errors.New("mobile operation in progress")
	case !time.Now().Before(d.expires):
		return errors.New("mobile expired")
	default:
		return nil
	}
}

// SignMobileControl creates an operator authorization for one mobile control
// transfer at the current epoch using domain gam.mobile.control.v1.
func SignMobileControl(privateKey ed25519.PrivateKey, machineID, sessionID, owner string, epoch uint64) (string, error) {
	return mobileauth.SignControl(privateKey, machineID, sessionID, owner, epoch)
}

func listedMobile(listing v1.MobileDiscovery, s v1.MobileSession, req v1.MobileStrictCreate) (v1.MobileSession, error) {
	for _, candidate := range listing.Mobiles {
		if candidate.ComputerSession != s.ComputerSession || candidate.DisplayID != s.DisplayID || candidate.Bound == nil {
			continue
		}
		if !candidate.Bound.Covers(*s.Bound) || !s.Bound.Covers(*candidate.Bound) || !slices.Equal(candidate.SharedChannels, s.SharedChannels) {
			continue
		}
		if candidate.ControlEpoch < s.ControlEpoch || candidate.ControlEpoch == s.ControlEpoch && candidate.ControlOwner != s.ControlOwner {
			return v1.MobileSession{}, errors.New("stale mobile control state")
		}
		if err := listing.ValidateBound(req, candidate); err != nil {
			return v1.MobileSession{}, err
		}
		return candidate, nil
	}
	return v1.MobileSession{}, errors.New("mobile session not found in listing")
}

// Refresh checks the redacted listing against the original mobile binding.
func (h *StrictMobile) Refresh(ctx context.Context) (v1.MobileSession, error) {
	d := h.state
	d.mu.Lock()
	if d.closed || d.busy {
		d.mu.Unlock()
		return v1.MobileSession{}, errors.New("mobile closed or busy")
	}
	s := cloneMobileSession(d.session)
	d.busy = true
	d.mu.Unlock()

	listing, err := d.client.DiscoverMobiles(ctx, s.MachineID)
	var current v1.MobileSession
	if err == nil {
		current, err = listedMobile(listing, s, d.request)
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil && !time.Now().Before(d.expires) {
		err = errors.New("mobile expired")
	}

	d.mu.Lock()
	d.busy = false
	d.observation = mobileObservation{}
	d.refreshErr = err
	if err != nil {
		d.mu.Unlock()
		return v1.MobileSession{}, err
	}
	d.session.Locked = current.Locked
	d.session.ActivePackage = current.ActivePackage
	d.session.Width = current.Width
	d.session.Height = current.Height
	d.session.Rotation = current.Rotation
	d.session.Displays = slices.Clone(current.Displays)
	d.session.ObservationNeeded = current.ObservationNeeded
	if current.ControlEpoch > s.ControlEpoch {
		d.session.Control.Token = ""
		d.session.ControlOwner = current.ControlOwner
		d.session.ControlEpoch = current.ControlEpoch
		d.session.Control.Mode = current.Control.Mode
		d.uncertain = false
	}
	result := cloneMobileSession(current)
	d.mu.Unlock()
	return result, nil
}

func (d *mobileState) beginObservation(token string, query *v1.DesktopElementQuery) (v1.MobileSession, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.readyLocked(); err != nil {
		return v1.MobileSession{}, err
	}
	session := cloneMobileSession(d.session)
	if session.Bound == nil || token != session.Control.Token || token == "" && session.Bound.InputPolicy != v1.MobilePolicyReadOnly {
		return v1.MobileSession{}, errors.New("invalid mobile token or operation in progress")
	}
	if query == nil {
		if err := session.Bound.ValidateScreenshot(v1.DesktopScreenshotOptions{}, session.DisplayID); err != nil {
			return v1.MobileSession{}, err
		}
	} else if err := session.Bound.ValidateSnapshot(*query); err != nil {
		return v1.MobileSession{}, err
	}
	d.observation = mobileObservation{}
	d.busy = true
	return session, nil
}

func (d *mobileState) finishObservation(ctx context.Context, next v1.MobileSession, observation mobileObservation, err error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.busy = false
	d.observation = mobileObservation{}
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.readyLocked(); err != nil {
		return err
	}
	if observation.id != "" && next.Bound.InputPolicy != v1.MobilePolicyReadOnly && d.seen[observation.id] {
		return errors.New("repeated mobile observation ID")
	}
	next.ObservationNeeded = false
	d.session = cloneMobileSession(next)
	d.observation = observation
	if observation.id != "" {
		d.seen[observation.id] = true
	}
	return nil
}

// Screenshot reads the full bound mobile display. Pass the current agent or
// manual token, or an empty string for a read-only mobile.
func (h *StrictMobile) Screenshot(ctx context.Context, token string) (v1.MobileScreenshotResult, error) {
	d := h.state
	session, err := d.beginObservation(token, nil)
	if err != nil {
		return v1.MobileScreenshotResult{}, err
	}
	data, headers, err := d.client.exchangeDesktop(ctx, desktopRequest{
		method: http.MethodGet, path: d.path + "/screenshot", token: token,
		tokenHeader: v1.MobileControlTokenHeader, wantStatus: http.StatusOK, png: true,
	})
	var shot v1.MobileScreenshotResult
	next := session
	var observation mobileObservation
	if err == nil {
		shot, err = decodeMobileScreenshot(session, data, headers)
	}
	if err == nil {
		updateMobileFrame(&next, v1.MobileFrame{DisplayID: shot.DisplayID, Width: shot.Width, Height: shot.Height, Rotation: shot.Rotation})
		err = shot.ValidateFor(next)
	}
	if err == nil {
		observation = mobileObservation{id: shot.ObservationID, frame: true}
	}
	if err := d.finishObservation(ctx, next, observation, err); err != nil {
		return v1.MobileScreenshotResult{}, err
	}
	return shot, nil
}

// Snapshot lists windows or reads the explicitly requested mobile tree.
func (h *StrictMobile) Snapshot(ctx context.Context, token string, q v1.DesktopElementQuery) (v1.MobileSnapshot, error) {
	d := h.state
	session, err := d.beginObservation(token, &q)
	if err != nil {
		return v1.MobileSnapshot{}, err
	}
	data, headers, err := d.client.exchangeDesktop(ctx, desktopRequest{
		method: http.MethodGet, path: mobileSnapshotPath(session.MachineID, session.ID, q), token: token,
		tokenHeader: v1.MobileControlTokenHeader, wantStatus: http.StatusOK,
	})
	var snapshot v1.MobileSnapshot
	next := session
	var observation mobileObservation
	if err == nil {
		err = v1.DecodeMobileJSON(data, &snapshot)
	}
	if err == nil {
		err = checkMobileObservationHeader(headers, snapshot.ObservationID, session.Bound.InputPolicy == v1.MobilePolicyReadOnly)
	}
	if err == nil {
		updateMobileFrame(&next, v1.MobileFrame{DisplayID: snapshot.DisplayID, Width: snapshot.Width, Height: snapshot.Height, Rotation: snapshot.Rotation})
		err = snapshot.ValidateFor(next, q)
	}
	if err == nil {
		observation = mobileSnapshotObservation(snapshot)
	}
	if err := d.finishObservation(ctx, next, observation, err); err != nil {
		return v1.MobileSnapshot{}, err
	}
	return snapshot, nil
}

func mobileSnapshotPath(mid, id string, q v1.DesktopElementQuery) string {
	_, rawQuery, hasQuery := strings.Cut(desktopSnapshotPath(mid, id, q), "?")
	path := mobilePath(mid, id) + "/snapshot"
	if hasQuery {
		return path + "?" + rawQuery
	}
	return path
}

func mobileSnapshotObservation(snapshot v1.MobileSnapshot) mobileObservation {
	observation := mobileObservation{id: snapshot.ObservationID, elements: make(map[string]v1.MobileUIElement, len(snapshot.Elements))}
	for _, element := range snapshot.Elements {
		element.Actions = slices.Clone(element.Actions)
		observation.elements[element.Ref] = element
	}
	return observation
}

func updateMobileFrame(session *v1.MobileSession, frame v1.MobileFrame) {
	if frame.DisplayID != session.DisplayID || frame.Rotation == session.Rotation {
		return
	}
	session.Width, session.Height, session.Rotation = frame.Width, frame.Height, frame.Rotation
	for i := range session.Displays {
		if session.Displays[i].ID == frame.DisplayID {
			session.Displays[i].Width = frame.Width
			session.Displays[i].Height = frame.Height
			session.Displays[i].Rotation = frame.Rotation
		}
	}
}

func decodeMobileScreenshot(session v1.MobileSession, data []byte, headers http.Header) (v1.MobileScreenshotResult, error) {
	observationID, err := mobileStringHeader(headers, v1.MobileObservationIDHeader, session.Bound.InputPolicy != v1.MobilePolicyReadOnly)
	if err != nil {
		return v1.MobileScreenshotResult{}, err
	}
	displayID, err := mobileStringHeader(headers, v1.MobileDisplayIDHeader, true)
	if err != nil {
		return v1.MobileScreenshotResult{}, err
	}
	width, err := mobileIntHeader(headers, v1.MobileWidthHeader, true, 1)
	if err != nil {
		return v1.MobileScreenshotResult{}, err
	}
	height, err := mobileIntHeader(headers, v1.MobileHeightHeader, true, 1)
	if err != nil {
		return v1.MobileScreenshotResult{}, err
	}
	rotation, err := mobileIntHeader(headers, v1.MobileRotationHeader, true, 0)
	if err != nil || !mobileRotation(rotation) {
		return v1.MobileScreenshotResult{}, fmt.Errorf("invalid mobile header %s", v1.MobileRotationHeader)
	}
	dpi, err := mobileIntHeader(headers, v1.MobileDPIHeader, false, 0)
	if err != nil {
		return v1.MobileScreenshotResult{}, err
	}
	scale, err := mobileFloatHeader(headers, v1.MobileScaleFactorHeader)
	if err != nil {
		return v1.MobileScreenshotResult{}, err
	}
	if err := validateMobilePNG(data, width, height); err != nil {
		return v1.MobileScreenshotResult{}, err
	}
	return v1.MobileScreenshotResult{
		PNG: data, ObservationID: observationID, Width: width, Height: height,
		Rotation: rotation, DisplayID: displayID, DPI: dpi, ScaleFactor: scale,
	}, nil
}

func validateMobilePNG(data []byte, width, height int) error {
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width != width || config.Height != height {
		return errors.New("invalid mobile PNG geometry")
	}
	const maxFramePixels = 8192 * 4320
	if width <= 0 || height <= 0 || width > maxFramePixels/height {
		return errors.New("mobile PNG exceeds pixel limit")
	}
	reader := bytes.NewReader(data)
	if _, err := png.Decode(reader); err != nil {
		return err
	}
	if reader.Len() != 0 {
		return errors.New("trailing data after mobile PNG")
	}
	return nil
}

func mobileStringHeader(headers http.Header, key string, required bool) (string, error) {
	values := headers.Values(key)
	if len(values) > 1 || len(values) == 1 && values[0] == "" || required && len(values) == 0 {
		return "", fmt.Errorf("invalid mobile header %s", key)
	}
	if len(values) == 0 {
		return "", nil
	}
	return values[0], nil
}

func mobileIntHeader(headers http.Header, key string, required bool, minimum int) (int, error) {
	value, err := mobileStringHeader(headers, key, required)
	if err != nil {
		return 0, err
	}
	if value == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < minimum {
		return 0, fmt.Errorf("invalid mobile header %s", key)
	}
	return n, nil
}

func mobileFloatHeader(headers http.Header, key string) (float64, error) {
	value, err := mobileStringHeader(headers, key, false)
	if err != nil {
		return 0, err
	}
	if value == "" {
		return 0, nil
	}
	n, err := strconv.ParseFloat(value, 64)
	if err != nil || n < 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, fmt.Errorf("invalid mobile header %s", key)
	}
	return n, nil
}

func mobileRotation(rotation int) bool {
	return rotation == 0 || rotation == 90 || rotation == 180 || rotation == 270
}

func checkMobileObservationHeader(headers http.Header, observationID string, optional bool) error {
	values := headers.Values(v1.MobileObservationIDHeader)
	if len(values) > 1 || len(values) == 1 && (observationID == "" || values[0] != observationID) || observationID != "" && len(values) == 0 {
		return fmt.Errorf("invalid mobile header %s", v1.MobileObservationIDHeader)
	}
	if !optional && observationID == "" {
		return fmt.Errorf("invalid mobile header %s", v1.MobileObservationIDHeader)
	}
	return nil
}

func (h *StrictMobile) Action(ctx context.Context, action v1.MobileStrictAction) (v1.MobileActionResult, error) {
	d := h.state
	session, err := d.beginAction(action)
	if err != nil {
		return v1.MobileActionResult{}, err
	}
	var result v1.MobileActionResult
	err = d.client.postDesktop(ctx, d.path+"/actions", action, "", http.StatusOK, &result)
	d.mu.Lock()
	d.busy = false
	if err != nil {
		if errors.Is(err, ErrMobileOutcomeUnknown) {
			d.uncertain = true
		}
		d.mu.Unlock()
		return v1.MobileActionResult{}, err
	}
	if err := action.ValidateResult(result, session); err != nil {
		d.uncertain = true
		d.mu.Unlock()
		return v1.MobileActionResult{}, desktopUnknown(err)
	}
	d.session.ObservationNeeded = result.ObservationNeeded
	d.session.ActivePackage = result.ActivePackage
	d.mu.Unlock()
	return result, nil
}

func (d *mobileState) beginAction(action v1.MobileStrictAction) (v1.MobileSession, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.readyLocked(); err != nil {
		return v1.MobileSession{}, err
	}
	session := cloneMobileSession(d.session)
	if session.Bound == nil {
		return v1.MobileSession{}, errors.New("mobile binding unavailable")
	}
	if err := action.ValidateFor(*session.Bound, session.Width, session.Height); err != nil {
		return v1.MobileSession{}, err
	}
	if action.ControlToken != session.Control.Token || action.ExpectedEpoch != session.ControlEpoch {
		return v1.MobileSession{}, errors.New("stale mobile lease")
	}
	if d.observation.id != action.ObservationID {
		return v1.MobileSession{}, errors.New(v1.CodeObservationRequired)
	}
	if action.Mode == "accessibility" {
		if err := action.ValidateElement(d.observation.elements[action.Ref]); err != nil {
			return v1.MobileSession{}, err
		}
	} else if action.CoordSpace == "frame" && !d.observation.frame {
		return v1.MobileSession{}, errors.New("mobile action requires a full frame")
	}
	d.observation = mobileObservation{}
	d.busy = true
	return session, nil
}

func (h *StrictMobile) Control(ctx context.Context, req v1.DesktopStrictControl, authorization string) (v1.DesktopControlResult, error) {
	d := h.state
	session, previousToken, err := d.beginControl(req, authorization)
	if err != nil {
		return v1.DesktopControlResult{}, err
	}
	var result v1.DesktopControlResult
	err = d.postControl(ctx, req, authorization, &result)
	d.mu.Lock()
	d.busy = false
	if err != nil {
		if errors.Is(err, ErrMobileOutcomeUnknown) {
			d.uncertain = true
		}
		d.mu.Unlock()
		return v1.DesktopControlResult{}, err
	}
	if err := req.ValidateResult(result, session.ID, previousToken); err != nil || d.tokens[result.Token] || d.closed {
		d.uncertain = true
		if err == nil {
			err = errors.New("stale mobile control receipt")
		}
		d.mu.Unlock()
		return v1.DesktopControlResult{}, desktopUnknown(err)
	}
	d.tokens[result.Token] = true
	d.session.Control = v1.DesktopControl{Mode: result.Mode, Token: result.Token}
	d.session.ControlOwner, d.session.ControlEpoch = result.ControlOwner, result.ControlEpoch
	d.session.ObservationNeeded = result.ObservationNeeded
	d.mu.Unlock()
	return result, nil
}

func (d *mobileState) postControl(ctx context.Context, req v1.DesktopStrictControl, authorization string, result *v1.DesktopControlResult) error {
	data, _, err := d.client.exchangeDesktop(ctx, desktopRequest{
		method: http.MethodPost, path: d.path + "/control", message: req, authorization: authorization,
		authHeader: mobileauth.AuthorizationHeader, wantStatus: http.StatusOK,
	})
	if err != nil {
		return err
	}
	if err := v1.DecodeMobileJSON(data, result); err != nil {
		return desktopUnknown(err)
	}
	return nil
}

func (d *mobileState) beginControl(req v1.DesktopStrictControl, authorization string) (v1.MobileSession, string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.readyLocked(); err != nil {
		return v1.MobileSession{}, "", err
	}
	session := cloneMobileSession(d.session)
	if session.Bound == nil {
		return v1.MobileSession{}, "", errors.New("mobile binding unavailable")
	}
	if err := req.ValidateForMobile(*session.Bound); err != nil {
		return v1.MobileSession{}, "", err
	}
	if !validDesktopSignature(authorization) || d.tokens[authorization] {
		return v1.MobileSession{}, "", errors.New("mobile control authorization required")
	}
	if req.ExpectedEpoch != session.ControlEpoch || req.ControlToken != "" && req.ControlToken != session.Control.Token || req.Owner == "agent" && session.ControlOwner != "manual" {
		return v1.MobileSession{}, "", errors.New("stale mobile transfer credentials")
	}
	d.observation = mobileObservation{}
	d.busy = true
	return session, session.Control.Token, nil
}

// Close invalidates local observations and sends one DELETE for this verified
// session. A failed close is returned to the caller and is never replayed.
func (h *StrictMobile) Close(ctx context.Context) error {
	d := h.state
	d.mu.Lock()
	if d.closed || !time.Now().Before(d.expires) {
		d.mu.Unlock()
		return errors.New("mobile closed or expired")
	}
	d.closed = true
	d.observation = mobileObservation{}
	d.mu.Unlock()
	_, _, err := d.client.exchangeDesktop(ctx, desktopRequest{
		method: http.MethodDelete, path: d.path, wantStatus: http.StatusNoContent,
	})
	return err
}

func cloneMobileProfile(profile v1.MobileProfile) v1.MobileProfile {
	profile.AllowedPackages = slices.Clone(profile.AllowedPackages)
	profile.Observations = slices.Clone(profile.Observations)
	profile.Actions = slices.Clone(profile.Actions)
	return profile
}

func cloneMobileSession(session v1.MobileSession) v1.MobileSession {
	if session.Bound != nil {
		bound := cloneMobileProfile(*session.Bound)
		session.Bound = &bound
	}
	session.Displays = slices.Clone(session.Displays)
	session.SharedChannels = slices.Clone(session.SharedChannels)
	return session
}

func redactedMobileSession(session v1.MobileSession) v1.MobileSession {
	session = cloneMobileSession(session)
	session.Control.Token = ""
	return session
}
