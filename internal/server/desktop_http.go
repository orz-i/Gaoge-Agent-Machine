package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

var errDesktopRequest = errors.New("invalid desktop request")

// A credential belongs to a single operation. In particular the old creation
// endpoint must reject a strict digest even if the entire body was lost.
func desktopHeaders(r *http.Request, allowed string) error {
	if len(r.Trailer) != 0 || len(r.Header.Values("Trailer")) != 0 || len(r.Header.Values("Content-Encoding")) != 0 {
		return errDesktopRequest
	}
	for key := range r.Header {
		name := http.CanonicalHeaderKey(key)
		if strings.HasPrefix(name, "X-Desktop-") || strings.HasPrefix(name, "X-Mobile-") || name == v1.ContentDigestHeader {
			if name != allowed || name != key {
				return errDesktopRequest
			}
		}
	}
	return nil
}

func desktopBodyHeaders(r *http.Request, allowed string) error {
	if r.URL.RawQuery != "" || r.URL.ForceQuery || desktopHeaders(r, allowed) != nil {
		return errDesktopRequest
	}
	types := r.Header.Values("Content-Type")
	if len(types) == 0 {
		return nil
	}
	media, parameters, err := mime.ParseMediaType(types[0])
	charset := parameters["charset"]
	if err != nil || len(types) != 1 || media != "application/json" || charset != "" && !strings.EqualFold(charset, "utf-8") {
		return errDesktopRequest
	}
	return nil
}

func readDesktopBody(w http.ResponseWriter, r *http.Request, dst any) error {
	var allowed string
	switch dst.(type) {
	case *v1.DesktopStrictCreate, *v1.MobileStrictCreate:
		allowed = v1.ContentDigestHeader
	case *v1.DesktopStrictControl:
		allowed = desktopauth.AuthorizationHeader
	}
	return readStrictBody(w, r, allowed, dst)
}

func readStrictBody(w http.ResponseWriter, r *http.Request, allowed string, dst any) error {
	if err := desktopBodyHeaders(r, allowed); err != nil {
		return err
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSON))
	if err != nil {
		return errors.Join(errDesktopRequest, err)
	}
	if len(r.Trailer) != 0 || r.ContentLength >= 0 && int64(len(data)) != r.ContentLength {
		return errDesktopRequest
	}
	if allowed == v1.ContentDigestHeader && v1.VerifyDesktopContentDigest(data, r.Header.Values(allowed)) != nil {
		return errDesktopRequest
	}
	if _, legacy := dst.(*v1.DesktopCreate); legacy && len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := v1.DecodeDesktopJSON(data, dst); err != nil {
		return errors.Join(errDesktopRequest, err)
	}
	return nil
}

func desktopReadRequest(r *http.Request, allowed string) error {
	if r.Method == http.MethodHead || r.URL.ForceQuery || r.ContentLength > 0 || desktopHeaders(r, allowed) != nil {
		return errDesktopRequest
	}
	if r.Body != nil && r.Body != http.NoBody {
		data, err := io.ReadAll(io.LimitReader(r.Body, 1))
		if err != nil || len(data) != 0 || len(r.Trailer) != 0 {
			return errDesktopRequest
		}
	}
	return nil
}

func desktopQuery(r *http.Request, allowed ...string) (url.Values, error) {
	raw := r.URL.RawQuery
	values, err := url.ParseQuery(raw)
	if err != nil || raw != "" && len(values) != strings.Count(raw, "&")+1 {
		return nil, errDesktopRequest
	}
	for key, items := range values {
		if len(items) != 1 || items[0] == "" || !slices.Contains(allowed, key) {
			return nil, errDesktopRequest
		}
	}
	return values, nil
}

type desktopRequest struct {
	s            *Server
	c            *computerSession
	ctx          context.Context
	w            http.ResponseWriter
	r            *http.Request
	finishManual func()
	writeFailed  bool
}

func (d *desktopRequest) legacyAllowed() bool {
	return d.ctx.Err() == nil && d.s.computerByID(d.c.info.ID) == d.c && d.s.checkLegacySession(d.c)
}

func (d *desktopRequest) checkLegacyTarget(ctx context.Context) error {
	if err := d.s.checkLegacyTarget(ctx, d.c); err != nil {
		return errors.Join(machine.ErrDesktopNotDelivered, err)
	}
	// The policy or indexed session may have changed during Inspect.
	if !d.legacyAllowed() {
		return errDenied
	}
	return nil
}

// Resolve the protocol from the admitted session, before choosing a decoder.
// The public controller must be able to cancel input without waiting on c.mu.
func (s *Server) desktopOperation(legacy, strict func(*desktopRequest) error) http.HandlerFunc {
	return s.strictOperation("desktop", machine.ErrDesktopNotDelivered, func(d *desktopRequest) error {
		if d.c.strict != nil {
			return strict(d)
		}
		if desktopHeaders(d.r, "") != nil {
			return errDesktopRequest
		}
		return legacy(d)
	})
}

func (s *Server) strictOperation(kind string, notDelivered error, run func(*desktopRequest) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := s.indexedComputer(r.PathValue("machine"), r.PathValue("session"), kind)
		if err != nil {
			desktopFailure(w, errors.Join(notDelivered, err))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), computerActionTimeout)
		stop := context.AfterFunc(c.ctx, cancel)
		defer func() { stop(); cancel() }()
		d := desktopRequest{s: s, c: c, ctx: ctx, r: r, w: w}
		defer d.endManual()
		if err := run(&d); err != nil {
			if kind == "desktop" && c.strict == nil {
				d.writeFailed = legacyDesktopFailure(w, err) || d.writeFailed
			} else {
				d.writeFailed = desktopFailure(w, err) || d.writeFailed
			}
		}
		// A buffered write can succeed even on a disconnected transport.
		// Flush rejections as well as successes before disarming watchManual.
		if !d.writeFailed && (c.strict != nil || c.mobile != nil || d.finishManual != nil) {
			if err := flushDesktopResponse(w); err != nil {
				d.writeFailed = true
				log.Print("GAM: failed to flush desktop response")
			}
		}
	}
}

func flushDesktopResponse(w http.ResponseWriter) error {
	err := http.NewResponseController(w).Flush()
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

func (d *desktopRequest) endManual() {
	if d.finishManual != nil {
		d.finishManual()
		d.finishManual = nil
	}
}

// Watch the transport only during this operation. Disarm before ServeHTTP's
// normal cancellation. The lease verifies the exact epoch and token again so
// a late disconnect cannot revoke a subsequent manual claim.
func (d *desktopRequest) watchManual(epoch uint64, token string) {
	if token == "" || d.c.strict.Info().ControlOwner != "manual" {
		return
	}
	d.watchDisconnect(func() error {
		return d.c.strict.DisconnectManual(context.Background(), epoch, token)
	})
}

func (d *desktopRequest) watchDisconnect(disconnect func() error) {
	d.endManual()
	if disconnect == nil {
		return
	}
	release := sync.OnceFunc(func() {
		err := disconnect()
		if err != nil && !errors.Is(err, machine.ErrDesktopControlDenied) && !errors.Is(err, machine.ErrMobileControlDenied) && !errors.Is(err, machine.ErrClosed) {
			log.Print("GAM: failed to release disconnected manual desktop control")
		}
	})
	stop := context.AfterFunc(d.r.Context(), release)
	d.finishManual = func() {
		if !stop() || d.r.Context().Err() != nil || d.writeFailed {
			release()
		}
	}
}

func (d *desktopRequest) observationToken() (string, error) {
	state := d.c.strict.Info()
	token, err := strictObservationToken(d.r, v1.DesktopControlTokenHeader, state.Bound.InputPolicy == v1.DesktopPolicyReadOnly)
	if err != nil {
		return "", err
	}
	if token != "" {
		d.watchManual(state.ControlEpoch, token)
	}
	return token, nil
}

func strictObservationToken(r *http.Request, header string, readOnly bool) (string, error) {
	if err := desktopReadRequest(r, header); err != nil {
		return "", err
	}
	values := r.Header.Values(header)
	if readOnly {
		if len(values) != 0 {
			return "", errDesktopRequest
		}
		return "", nil
	}
	if len(values) == 0 {
		return "", errDenied
	}
	if len(values) != 1 || values[0] == "" || strings.ContainsAny(values[0], ", \t\r\n") {
		return "", errDesktopRequest
	}
	return values[0], nil
}

func (d *desktopRequest) screenshot() error {
	values, err := desktopQuery(d.r, "displayId")
	if err != nil {
		return err
	}
	token, err := d.observationToken()
	if err != nil {
		return err
	}
	if id := values.Get("displayId"); id != "" && id != d.c.strict.Info().DisplayID {
		return errDesktopRequest
	}
	shot, err := d.c.strict.Screenshot(d.ctx, token, v1.DesktopScreenshotOptions{DisplayID: values.Get("displayId")})
	if err != nil {
		return err
	}
	return d.writeObservation(shot.ObservationID, "image/png", shot.PNG, shot)
}

func (d *desktopRequest) snapshot() error {
	values, err := desktopQuery(d.r, "includeTree", "windowId", "role", "name", "automationId", "maxDepth", "maxElements")
	if err != nil {
		return err
	}
	query, err := parseDesktopElementQuery(values)
	if err != nil || !validStrictTreeQuery(values, query) {
		return errDesktopRequest
	}
	token, err := d.observationToken()
	if err != nil {
		return err
	}
	snapshot, err := d.c.strict.Snapshot(d.ctx, token, query)
	if err != nil {
		return err
	}
	data, err := v1.EncodeDesktopJSON(snapshot)
	if err != nil {
		return err
	}
	frame := v1.DesktopScreenshotResult{DisplayID: snapshot.DisplayID, Width: snapshot.Width, Height: snapshot.Height}
	return d.writeObservation(snapshot.ObservationID, "application/json", data, frame)
}

func validStrictTreeQuery(values url.Values, q v1.DesktopElementQuery) bool {
	if len(values) == 0 {
		return true
	}
	if values.Get("includeTree") != "true" || q.WindowID == "" {
		return false
	}
	for key, n := range map[string]int{"maxDepth": q.MaxDepth, "maxElements": q.MaxElements} {
		if values.Has(key) && (n < 1 || values.Get(key) != strconv.Itoa(n)) {
			return false
		}
	}
	return true
}

func (d *desktopRequest) writeObservation(id, media string, data []byte, frame v1.DesktopScreenshotResult) error {
	return d.writeStrictObservation(id, d.c.strict.CheckObservation, func() {
		setDesktopScreenshotResultHeaders(d.w, frame)
		d.w.Header().Set(v1.DesktopObservationIDHeader, id)
	}, media, data)
}

func (d *desktopRequest) writeStrictObservation(id string, check func(context.Context, string) error, setHeaders func(), media string, data []byte) error {
	if err := setWriteDeadline(d.w, 10*time.Second); err != nil {
		d.writeFailed = true
		return err
	}
	if err := check(d.ctx, id); err != nil {
		return err
	}
	setHeaders()
	d.write(media, data)
	return nil
}

func (d *desktopRequest) action() error {
	var req v1.DesktopStrictAction
	if err := readDesktopBody(d.w, d.r, &req); err != nil {
		return err
	}
	d.watchManual(req.ExpectedEpoch, req.ControlToken)
	result, err := d.c.strict.Action(d.ctx, req)
	if err != nil {
		if !errors.Is(err, machine.ErrDesktopNotDelivered) {
			return errors.Join(machine.ErrDesktopOutcomeUnknown, err)
		}
		return err
	}
	return d.receipt(result)
}

func (d *desktopRequest) transfer() error {
	var req v1.DesktopStrictControl
	if err := readDesktopBody(d.w, d.r, &req); err != nil {
		return err
	}
	// A rejected handback or reclaim can still carry the current manual
	// credential. On success replace its watcher with the new grant's.
	d.watchManual(req.ExpectedEpoch, req.ControlToken)
	g := d.c.grant
	state := d.c.strict.Info()
	if err := g.policy.AuthorizeControl(g.target, *state.Bound, state.ID, req, d.r.Header.Values(desktopauth.AuthorizationHeader)); err != nil {
		// An invalid signature alone must not terminate another owner's session.
		return errors.Join(errDenied, machine.ErrDesktopNotDelivered, err, d.c.reauthorizeDesktop(d.ctx, *state.Bound))
	}
	grant, err := d.c.strict.Control(d.ctx, req, true)
	if err != nil {
		return errors.Join(machine.ErrDesktopNotDelivered, err)
	}
	if grant.ControlOwner == "manual" {
		d.watchManual(grant.ControlEpoch, grant.Token)
	}
	return d.receipt(grant)
}

func (d *desktopRequest) receipt(value any) error {
	data, err := v1.EncodeDesktopJSON(value)
	if err != nil || d.ctx.Err() != nil {
		return errors.Join(machine.ErrDesktopOutcomeUnknown, err, d.ctx.Err())
	}
	if d.c.guest != nil {
		// Preserve the original mode/token JSON line, including its LF.
		data = append(data, '\n')
	}
	d.write("application/json", data)
	return nil
}

func (d *desktopRequest) write(media string, data []byte) {
	d.w.Header().Set("Content-Type", media)
	if err := writeDesktopBody(d.w, data); err != nil {
		d.writeFailed = true
		log.Print("GAM: failed to write desktop response")
	}
}

func writeDesktopBody(w http.ResponseWriter, data []byte) error {
	n, err := w.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}
