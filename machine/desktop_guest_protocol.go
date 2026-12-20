package machine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type guestRequest struct {
	ID     uint64  `json:"id"`
	Nonce  string  `json:"nonce"`
	Op     string  `json:"op"`
	View   string  `json:"view,omitempty"`
	Target string  `json:"target,omitempty"`
	X      *int    `json:"x,omitempty"`
	Y      *int    `json:"y,omitempty"`
	Key    string  `json:"key,omitempty"`
	Text   *string `json:"text,omitempty"`
}

// Only the active window, focus and their revision may change, and only as
// a result of an explicit transition between the editor and its own dialog.
type guestIdentity struct {
	Nonce         string `json:"nonce"`
	WorkerVersion string `json:"workerVersion"`
	AppID         string `json:"appId"`
	AppVersion    string `json:"appVersion"`
	PID           int    `json:"pid"`
	Start         int64  `json:"start"`
	WorkerPID     int    `json:"workerPid"`
	WorkerStart   int64  `json:"workerStart"`
	ManagerPID    int    `json:"managerPid"`
	ManagerStart  int64  `json:"managerStart"`
	ServerPID     int    `json:"serverPid"`
	ServerStart   int64  `json:"serverStart"`
	Display       string `json:"display"`
	Root          int    `json:"root"`
	Input         string `json:"input"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	Window        int    `json:"window"`
}

type guestEvidence struct {
	guestIdentity
	Active   int `json:"active"`
	Focus    int `json:"focus"`
	Widget   int `json:"widget"`
	X        int `json:"x"`
	Y        int `json:"y"`
	W        int `json:"w"`
	H        int `json:"h"`
	Revision int `json:"revision"`
}

type guestReply struct {
	Type          string        `json:"type"`
	ID            uint64        `json:"id,omitempty"`
	Op            string        `json:"op,omitempty"`
	OK            bool          `json:"ok,omitempty"`
	Error         string        `json:"error,omitempty"`
	Delivery      string        `json:"delivery,omitempty"`
	Lost          bool          `json:"lost,omitempty"`
	Stopped       bool          `json:"stopped,omitempty"`
	Released      bool          `json:"released,omitempty"`
	Reclaimed     bool          `json:"reclaimed,omitempty"`
	Verified      bool          `json:"verified,omitempty"`
	Nonce         string        `json:"nonce,omitempty"`
	WorkerVersion string        `json:"workerVersion,omitempty"`
	Evidence      guestEvidence `json:"evidence,omitempty"`
	View          string        `json:"view,omitempty"`
	Chunk         *int          `json:"chunk,omitempty"`
	Data          string        `json:"data,omitempty"`
	Bytes         int           `json:"bytes,omitempty"`
	SHA256        string        `json:"sha256,omitempty"`
}

type guestResult struct {
	guestReply
	png []byte
}

const desktopMaxPNGBytes = 8 << 20

var (
	guestDisplayName = regexp.MustCompile(`^:[0-9]+$`)
	guestTkVersion   = regexp.MustCompile(`^8\.6\.[0-9]+$`)
	guestIDLEVersion = regexp.MustCompile(`^3\.11\.[0-9]+$`)
	guestHash        = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// The image ID pins the patch level. The two embedded adapters rely on the
// Bookworm Tk and idlelib API families, even for an approved image.
func (e guestEvidence) validApplication() bool {
	return e.AppID == guestTkEditor && guestTkVersion.MatchString(e.AppVersion) ||
		e.AppID == guestIDLEEditor && guestIDLEVersion.MatchString(e.AppVersion)
}

func (e guestEvidence) validProcesses() bool {
	pids := []int{e.PID, e.WorkerPID, e.ManagerPID, e.ServerPID}
	slices.Sort(pids)
	return pids[0] > 1 && len(slices.Compact(pids)) == len(pids) && e.WorkerStart > 0 &&
		e.WorkerStart <= e.ManagerStart && e.ManagerStart <= e.ServerStart && e.ServerStart <= e.Start
}

func (e guestEvidence) validScreen(req v1.DesktopStrictCreate) bool {
	return guestDisplayName.MatchString(e.Display) && guestHash.MatchString(e.Input) && e.Root > 0 && e.Window > 0 && e.Window != e.Root &&
		e.Width == req.Width && e.Height == req.Height && e.Active == e.Window && e.validFocus() &&
		e.X == 0 && e.Y == 0 && e.W == e.Width && e.H == e.Height && e.Revision >= 0
}

func (e guestEvidence) validFocus() bool {
	return e.Focus > 0 && e.Focus != e.Root && e.Widget > 0 && e.Widget != e.Root
}

// xvfb-1 stamps a flat object of ASCII strings and integers with Python's
// json.dumps(sort_keys=True), including its spaces. Preserve integer precision.
func (e guestEvidence) stamp() (string, error) {
	data, err := json.Marshal(e)
	if err != nil {
		return "", err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return "", err
	}
	parts := make([]string, 0, len(fields))
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		parts = append(parts, fmt.Sprintf("%q: %s", key, fields[key]))
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte("{"+strings.Join(parts, ", ")+"}"))), nil
}

func (r guestReply) checkView() error {
	stamp, err := r.Evidence.stamp()
	if err != nil || r.View != stamp {
		return errors.Join(ErrDesktopEvidenceLost, errors.New("desktop view does not match worker evidence"), err)
	}
	return nil
}

func (g *guestDesktop) bindReady(msg guestReply, req v1.DesktopStrictCreate, nonce string) error {
	e := msg.Evidence
	if msg != (guestReply{Type: "ready", Evidence: e, View: msg.View}) || e.Nonce != nonce ||
		e.WorkerVersion != desktopGuestWorkerVersion || !e.validApplication() || !e.validProcesses() || !e.validScreen(req) {
		return fmt.Errorf("%w: invalid initial desktop evidence", ErrDesktopEvidenceLost)
	}
	bound := guestProfile(e.AppID)
	if !bound.Covers(req.Require) {
		return v1.ErrCapabilityUnavailable
	}
	if err := msg.checkView(); err != nil {
		return err
	}
	bound.Actions = slices.Clone(req.Require.Actions)
	g.initial, g.current, g.view = e, e, msg.View
	g.binding.Bound = bound
	g.binding.Instance = g.instance + "/" + e.Nonce + "/" + msg.View
	g.binding.IsolationID = g.binding.Instance + "/" + e.Input
	g.binding.Display = v1.DesktopDisplay{ID: e.Display, Name: "Xvfb", Primary: true, Width: e.Width, Height: e.Height, ScaleFactor: 1}
	return nil
}

func (g *guestDesktop) validTransition(req guestRequest, e guestEvidence) bool {
	if e.guestIdentity != g.initial.guestIdentity || e.Revision <= g.current.Revision || e.Active == g.current.Active {
		return false
	}
	main := g.initial
	if e.Active == main.Window {
		main.Revision = e.Revision
		popup := g.current
		return e == main && (req.hits(popup.X, popup.Y, popup.W, popup.H) || req.Op == "key" && (req.Key == "Escape" || req.Key == "Return"))
	}
	// Only the About button opens a dialog in the two xvfb-1 editors.
	return req.hits(136, 8, 96, 32) && g.current.Active == main.Window && e.isDialog(main)
}

func (req guestRequest) hits(x, y, w, h int) bool {
	return req.Op == "click" && req.X != nil && req.Y != nil && *req.X >= x && *req.X < x+w && *req.Y >= y && *req.Y < y+h
}

func (e guestEvidence) isDialog(main guestEvidence) bool {
	return e.Active > 0 && e.Active != main.Root && e.validFocus() && e.Focus != main.Focus && e.Widget != main.Widget &&
		e.W == 288 && e.H == 128 && e.X == (e.Width-e.W)/2 && e.Y == (e.Height-e.H)/2
}

func (r guestReply) completion(req guestRequest) error {
	want := guestReply{Type: "result", ID: req.ID, Op: req.Op, Stopped: true, Released: true}
	if r.OK {
		want.OK, want.Verified, want.Evidence, want.View = true, r.Verified, r.Evidence, r.View
		want.Reclaimed = req.Op == "close"
		if req.Op == "screenshot" {
			want.Type, want.Bytes, want.SHA256 = "done", r.Bytes, r.SHA256
		}
	} else {
		want.Nonce, want.WorkerVersion = req.Nonce, desktopGuestWorkerVersion
		want.Delivery, want.Error = v1.DesktopDeliveryNotDelivered, r.Error
		if r == want && r.Error != "" {
			return fmt.Errorf("%w: %s", ErrDesktopStaleObservation, r.Error)
		}
	}
	if !r.OK || r != want {
		message := r.Error
		if message == "" {
			message = "private desktop completion or release unconfirmed"
		}
		return errors.New(message)
	}
	return nil
}

// xvfb-1 only reads back non-empty inserts and actual Save draft button
// clicks. Even a successful key event carries no editor-effect guarantee.
func (g *guestDesktop) canVerify(req guestRequest) bool {
	switch req.Op {
	case "type":
		return req.Text != nil && *req.Text != ""
	case "click":
		return g.current.Active == g.initial.Window && req.hits(8, 8, 120, 32)
	}
	return false
}

func (g *guestDesktop) acceptReply(req guestRequest, r guestReply) error {
	if err := r.completion(req); err != nil {
		return err
	}
	if r.Verified && !g.canVerify(req) {
		return errors.New("unexpected desktop readback claim")
	}
	if r.View != g.view && g.validTransition(req, r.Evidence) {
		if err := r.checkView(); err != nil {
			return err
		}
		g.current, g.view = r.Evidence, r.View
	}
	if r.View != g.view || r.Evidence != g.current {
		return errors.New("private desktop binding changed")
	}
	return nil
}

func (s *desktopPTY) readGuestReply(ctx context.Context, id uint64) (guestReply, error) {
	line, err := s.readLine(ctx)
	if err != nil {
		return guestReply{}, err
	}
	var reply guestReply
	if err := v1.DecodeDesktopJSON([]byte(line), &reply); err != nil {
		return guestReply{}, fmt.Errorf("private desktop reply: %w", err)
	}
	if reply.Type == "fatal" {
		message := reply.Error
		if message == "" {
			message = "private desktop worker failed"
		}
		return guestReply{}, errors.New(message)
	}
	if reply.ID != id {
		return guestReply{}, errors.New("invalid private desktop response or request ID")
	}
	return reply, nil
}

func (g *guestDesktop) send(req *guestRequest) error {
	s := g.pty
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	if req.Op == "close" {
		// Even if we have to interrupt a pending batch, no new batch may
		// slip in between this decision and the transport shutdown.
		s.closed = true
	}
	if g.fault != nil {
		return g.fault
	}
	if g.pending {
		// Only forced teardown may overlap a command. Abort the transport
		// without sending a second command or consuming the first reply.
		return ErrDesktopOutcomeUnknown
	}
	if s.nextID >= 1<<53-1 {
		return errors.New("private desktop request ID exhausted")
	}
	s.nextID++
	req.ID, req.Nonce = s.nextID, g.initial.Nonce
	switch req.Op {
	case "screenshot", "type", "key", "click":
		req.View = g.view
	}
	if err := json.NewEncoder(s.term).Encode(req); err != nil {
		g.fault = fmt.Errorf("%w: send desktop %s: %w", ErrDesktopEvidenceLost, req.Op, err)
		return g.fault
	}
	g.pending = true
	return nil
}

func (r guestReply) validChunk() bool {
	return r.Chunk != nil && len(r.Data) > 0 && len(r.Data) <= 32<<10 && !strings.ContainsAny(r.Data, "\r\n") &&
		r == (guestReply{Type: "chunk", ID: r.ID, Chunk: r.Chunk, Data: r.Data})
}

func (g *guestDesktop) receive(ctx context.Context, req guestRequest) (guestResult, error) {
	var png []byte
	for chunk := 0; ; chunk++ {
		r, err := g.pty.readGuestReply(ctx, req.ID)
		if err != nil {
			return guestResult{}, err
		}
		if req.Op == "screenshot" && r.Type == "chunk" {
			if !r.validChunk() {
				return guestResult{}, errors.New("invalid private desktop chunk")
			}
			png, err = appendDesktopChunk(png, chunk, *r.Chunk, r.Data)
			if err != nil {
				return guestResult{}, err
			}
			continue
		}
		if err := g.acceptReply(req, r); err != nil {
			return guestResult{}, err
		}
		if req.Op == "screenshot" && (len(png) == 0 || !bytes.HasPrefix(png, []byte("\x89PNG\r\n\x1a\n")) || r.Bytes != len(png) || r.SHA256 != fmt.Sprintf("%x", sha256.Sum256(png))) {
			return guestResult{}, errors.New("private desktop screenshot integrity check failed")
		}
		return guestResult{guestReply: r, png: png}, nil
	}
}

func appendDesktopChunk(image []byte, expected, actual int, data string) ([]byte, error) {
	if actual != expected {
		return nil, errors.New("desktop screenshot chunks are out of order")
	}
	decoded, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(image)+len(decoded) > desktopMaxPNGBytes {
		return nil, errors.New("invalid or oversized desktop screenshot")
	}
	return append(image, decoded...), nil
}

// Dispatch calls Binding before taking the lease read lock. No mutex spans
// the receipt wait. Even on revocation, drain this batch before Stop follows.
func (g *guestDesktop) exchange(ctx context.Context, req guestRequest, dispatch StrictDesktopDispatch) (guestResult, error) {
	if err := ctx.Err(); err != nil {
		return guestResult{}, err
	}
	if dispatch == nil {
		dispatch = func(send func() error) error { return send() }
	}
	var sent bool
	sendErr := dispatch(func() error {
		err := g.send(&req)
		sent = err == nil
		return err
	})
	if !sent {
		if sendErr == nil {
			return guestResult{}, errors.New("missing desktop dispatch")
		}
		return guestResult{}, sendErr
	}
	parent := ctx
	if req.Op != "stop" {
		parent = context.WithoutCancel(ctx)
	}
	await, cancel := context.WithTimeout(parent, 3500*time.Millisecond)
	defer cancel()
	r, err := g.receive(await, req)
	g.pty.mu.Lock()
	defer g.pty.mu.Unlock()
	g.pending = false
	if err != nil && !errors.Is(err, ErrDesktopStaleObservation) {
		g.fault = fmt.Errorf("%w: receive desktop %s: %w", ErrDesktopEvidenceLost, req.Op, err)
		return guestResult{}, errors.Join(g.fault, sendErr)
	}
	if sendErr != nil || err != nil || ctx.Err() != nil {
		return guestResult{}, errors.Join(sendErr, err, ctx.Err())
	}
	return r, nil
}
