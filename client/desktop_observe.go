package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"math"
	"net/http"
	"slices"
	"strconv"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type desktopObservation struct {
	id       string
	frame    bool
	mapping  desktopMapping
	target   string
	windows  map[string]v1.DesktopWindow
	elements map[string]v1.DesktopUIElement
}

// Screenshot reads the full bound display. Pass the current agent or manual
// token, or an empty string for a read-only desktop.
func (h *StrictDesktop) Screenshot(ctx context.Context, token string) (v1.DesktopScreenshotResult, error) {
	d := h.state
	s, err := d.beginObservation(token, nil)
	if err != nil {
		return v1.DesktopScreenshotResult{}, err
	}
	data, headers, err := d.client.exchangeDesktop(ctx, desktopRequest{
		method: http.MethodGet, path: d.path + "/screenshot", token: token, wantStatus: http.StatusOK, png: true,
	})
	var shot v1.DesktopScreenshotResult
	if err == nil {
		shot, err = decodeDesktopPNG(*s, data, headers)
	}
	o := desktopObservation{id: shot.ObservationID, frame: true, mapping: desktopMapping{scale: shot.ScaleFactor}}
	if err := d.finishObservation(ctx, s, o, err); err != nil {
		return v1.DesktopScreenshotResult{}, err
	}
	return shot, nil
}

// Snapshot lists windows with an empty query. To read a tree, set IncludeTree
// and use a WindowID from the preceding list with the same control token.
func (h *StrictDesktop) Snapshot(ctx context.Context, token string, query v1.DesktopElementQuery) (v1.DesktopSnapshot, error) {
	d := h.state
	s, err := d.beginObservation(token, &query)
	if err != nil {
		return v1.DesktopSnapshot{}, err
	}
	data, headers, err := d.client.exchangeDesktop(ctx, desktopRequest{
		method: http.MethodGet, path: desktopSnapshotPath(s.MachineID, s.ID, query), token: token, wantStatus: http.StatusOK,
	})
	var snapshot v1.DesktopSnapshot
	var observation desktopObservation
	if err == nil {
		err = v1.DecodeDesktopJSON(data, &snapshot)
	}
	if err == nil {
		clearDesktopPasswords(snapshot.Elements)
		observation, err = inspectSnapshot(*s, query, snapshot, headers)
	}
	if err := d.finishObservation(ctx, s, observation, err); err != nil {
		return v1.DesktopSnapshot{}, err
	}
	return snapshot, nil
}

func (d *desktopState) beginObservation(token string, query *v1.DesktopElementQuery) (*v1.DesktopSession, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.ready(); err != nil {
		return nil, err
	}
	s := d.session
	if token != s.Control.Token || token == "" && s.Bound.InputPolicy != v1.DesktopPolicyReadOnly || d.active != nil {
		return nil, errors.New("invalid desktop token or operation in progress")
	}
	if query == nil {
		if err := s.Bound.ValidateScreenshot(v1.DesktopScreenshotOptions{}, s.DisplayID); err != nil {
			return nil, err
		}
	} else {
		if err := s.Bound.ValidateSnapshot(*query); err != nil {
			return nil, err
		}
		if query.IncludeTree && d.observation.windows[query.WindowID].ID == "" {
			return nil, v1.ErrElementStale
		}
	}
	d.active = &s
	return &s, nil
}

func (d *desktopState) finishObservation(ctx context.Context, s *v1.DesktopSession, o desktopObservation, err error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.active != s {
		return errors.Join(err, errors.New("desktop changed during observation"))
	}
	previous := d.observation.windows[o.target]
	d.invalidate()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.ready(); err != nil {
		return err
	}
	if o.target != "" && !sameDesktopWindow(previous, o.windows[o.target]) {
		return v1.ErrElementStale
	}
	if o.id != "" && d.seen[o.id] {
		return errors.New("repeated desktop observation ID")
	}
	if err := d.mapping.merge(o.mapping); err != nil {
		return err
	}
	if o.id != "" {
		d.seen[o.id] = true
	}
	d.observation = o
	return nil
}

func sameDesktopWindow(listed, current v1.DesktopWindow) bool {
	return listed.ID == current.ID && listed.PID == current.PID &&
		(listed.ProcessName == "" || current.ProcessName == "" || listed.ProcessName == current.ProcessName)
}

func inspectSnapshot(s v1.DesktopSession, query v1.DesktopElementQuery, snapshot v1.DesktopSnapshot, headers http.Header) (desktopObservation, error) {
	var o desktopObservation
	if err := snapshot.ValidateFor(s, query); err != nil {
		return o, err
	}
	mapping, err := checkSnapshotHeaders(headers, s, snapshot)
	if err != nil {
		return o, err
	}
	if len(snapshot.Elements) > query.WithDefaults().MaxElements {
		return o, v1.ErrElementStale
	}
	o.id, o.target, o.mapping = snapshot.ObservationID, query.WindowID, mapping
	o.windows = make(map[string]v1.DesktopWindow, len(snapshot.Windows))
	for _, w := range snapshot.Windows {
		if w.ID == "" || o.windows[w.ID].ID != "" || w.DisplayID != "" && w.DisplayID != s.DisplayID {
			return o, v1.ErrElementStale
		}
		w.Title = ""
		o.windows[w.ID] = w
	}
	if !validActiveWindow(snapshot, o.windows) {
		return o, v1.ErrElementStale
	}
	if query.IncludeTree && o.windows[query.WindowID].ID == "" {
		return o, v1.ErrElementStale
	}
	o.elements = make(map[string]v1.DesktopUIElement, len(snapshot.Elements))
	for _, e := range snapshot.Elements {
		o.elements[e.Ref] = v1.DesktopUIElement{
			Ref: e.Ref, WindowID: e.WindowID, Actions: slices.Clone(e.Actions), Enabled: e.Enabled, ReadOnly: e.ReadOnly,
		}
	}
	return o, nil
}

func validActiveWindow(snapshot v1.DesktopSnapshot, windows map[string]v1.DesktopWindow) bool {
	active := snapshot.ActiveWindow
	return active == nil || active.ID != "" && (active.DisplayID == "" || active.DisplayID == snapshot.DisplayID) &&
		sameDesktopWindow(windows[active.ID], *active)
}

func checkObservationHeaders(headers http.Header, observationID, displayID string) error {
	for key, want := range map[string]string{v1.DesktopObservationIDHeader: observationID, v1.DesktopDisplayIDHeader: displayID} {
		values := headers.Values(key)
		if len(values) > 1 || len(values) == 1 && (want == "" || values[0] != want) {
			return fmt.Errorf("invalid desktop header %s", key)
		}
	}
	return nil
}

func checkSnapshotHeaders(headers http.Header, s v1.DesktopSession, snapshot v1.DesktopSnapshot) (desktopMapping, error) {
	if err := checkObservationHeaders(headers, snapshot.ObservationID, snapshot.DisplayID); err != nil {
		return desktopMapping{}, err
	}
	mapping := selectedMapping(snapshot.DisplayID, snapshot.Displays)
	geometry := v1.DesktopScreenshotResult{
		Width: snapshot.Width, Height: snapshot.Height, DisplayWidth: s.Width, DisplayHeight: s.Height,
		ScaleFactor: mapping.scale,
	}
	if err := checkFrameHeaders(&geometry, headers); err != nil {
		return desktopMapping{}, err
	}
	mapping.scale = geometry.ScaleFactor
	return mapping, nil
}

func decodeDesktopPNG(s v1.DesktopSession, data []byte, headers http.Header) (v1.DesktopScreenshotResult, error) {
	shot := v1.DesktopScreenshotResult{
		PNG: data, DisplayID: headers.Get(v1.DesktopDisplayIDHeader), ObservationID: headers.Get(v1.DesktopObservationIDHeader),
	}
	if err := checkObservationHeaders(headers, shot.ObservationID, shot.DisplayID); err != nil {
		return shot, err
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return shot, err
	}
	shot.Width, shot.Height = config.Width, config.Height
	if err := checkFrameHeaders(&shot, headers); err != nil {
		return shot, err
	}
	if err := shot.ValidateFor(s); err != nil {
		return shot, err
	}
	// Bound decoded memory independently of the compressed body size. Check
	// every chunk, including the final checksum, before publishing the frame.
	const maxFramePixels = 8192 * 4320
	if shot.Width > maxFramePixels/shot.Height {
		return shot, errors.New("desktop PNG exceeds pixel limit")
	}
	reader := bytes.NewReader(data)
	if _, err := png.Decode(reader); err != nil {
		return shot, err
	}
	if reader.Len() != 0 {
		return shot, errors.New("trailing data after desktop PNG")
	}
	return shot, nil
}

func checkFrameHeaders(shot *v1.DesktopScreenshotResult, headers http.Header) error {
	if len(headers.Values(v1.DesktopRegionHeader)) != 0 {
		return errors.New("unexpected desktop region")
	}
	for key, dest := range map[string]*int{
		v1.DesktopWidthHeader: &shot.Width, v1.DesktopHeightHeader: &shot.Height,
		v1.DesktopDisplayWidthHeader: &shot.DisplayWidth, v1.DesktopDisplayHeightHeader: &shot.DisplayHeight,
	} {
		if values := headers.Values(key); len(values) != 0 {
			n, err := strconv.Atoi(values[0])
			if len(values) != 1 || err != nil || n <= 0 || *dest != 0 && n != *dest {
				return fmt.Errorf("invalid desktop header %s", key)
			}
			*dest = n
		}
	}
	return checkScaleHeader(&shot.ScaleFactor, headers.Values(v1.DesktopScaleFactorHeader))
}

func checkScaleHeader(scale *float64, values []string) error {
	if len(values) == 0 {
		return nil
	}
	factor, err := strconv.ParseFloat(values[0], 64)
	if len(values) != 1 || err != nil || factor <= 0 || math.IsNaN(factor) || math.IsInf(factor, 0) ||
		*scale != 0 && factor != *scale {
		return errors.New("invalid desktop scale factor")
	}
	*scale = factor
	return nil
}
