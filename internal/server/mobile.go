package server

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/mobileauth"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/android"
)

type AndroidBackend interface {
	ListDevices(context.Context) ([]android.DeviceInfo, error)
	InspectDevice(context.Context, string) (android.DeviceInfo, error)
	Discover(context.Context, string, android.DiscoverOptions) (v1.MobileDiscovery, android.DeviceTarget, string, error)
	InstanceFingerprint(android.DeviceInfo, int) string
	GuestSHA256(string) (string, error)
	StartStrictSession(context.Context, machine.StrictMobileOptions, android.DeviceInfo, android.DeviceTarget) (*machine.StrictMobileSession, v1.MobileSession, error)
	Close() error
}

var _ AndroidBackend = (*android.Backend)(nil)

type mobileGrant struct {
	policy   mobileauth.Policy
	target   mobileauth.Target
	instance string
}

func (g mobileGrant) check(ctx context.Context, bound v1.MobileProfile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := g.policy.Reauthorize(g.target, bound); err != nil {
		return errors.Join(errDenied, err)
	}
	return nil
}

type mobileOffers struct {
	mobileGrant
	discovery v1.MobileDiscovery
	device    android.DeviceInfo
	rawTarget android.DeviceTarget
	instances map[string]string
}

func (o mobileOffers) instanceFor(tier string) string {
	return o.instances[tier]
}

func toMobileAuthTarget(t android.DeviceTarget) mobileauth.Target {
	return mobileauth.Target{
		MachineID:        t.MachineID,
		BuildFingerprint: t.BuildFingerprint,
		WorkerVersion:    t.WorkerVersion,
		WorkerSHA256:     t.WorkerSHA256,
		Transport:        t.Transport,
	}
}

func androidMachineInfo(dev android.DeviceInfo, terminal bool) v1.Machine {
	return v1.Machine{
		ID: dev.ID, Backend: "android", Workspace: "", State: dev.State,
		Terminal: terminal, Browser: false, Desktop: false,
		OS: "android", Arch: dev.Arch, DefaultShell: DefaultShellForBackend("android"),
	}
}

func (s *Server) androidDiscoverable(policy mobileauth.Policy, dev android.DeviceInfo) bool {
	if dev.Transport == "tcp" && !s.mobileFlags.AllowInsecureTCP {
		return false
	}
	return policy.MayDiscover(dev.ID)
}

func (s *Server) androidTarget(ctx context.Context, id string) (v1.Machine, error) {
	policy, err := s.mobilePolicy.Read(s.mobileFlags)
	if err != nil || !policy.MayDiscover(id) {
		return v1.Machine{}, errNotFound
	}
	dev, err := s.android.InspectDevice(ctx, id)
	if err != nil {
		return v1.Machine{}, err
	}
	if dev.ID != id || !s.androidDiscoverable(policy, dev) {
		return v1.Machine{}, errNotFound
	}
	return androidMachineInfo(dev, s.androidSandboxFor(policy, dev).Terminal), nil
}

func (s *Server) androidSandboxFor(policy mobileauth.Policy, dev android.DeviceInfo) mobileauth.SandboxAccess {
	if s.android == nil || s.androidGuest == nil || !s.mobileFlags.AllowSandbox || dev.Arch == "" {
		return mobileauth.SandboxAccess{}
	}
	sha, err := s.android.GuestSHA256(dev.Arch)
	if err != nil {
		return mobileauth.SandboxAccess{}
	}
	return policy.SandboxFor(mobileauth.SandboxTarget{
		MachineID: dev.ID, BuildFingerprint: dev.BuildFingerprint,
		Transport: dev.Transport, GuestSHA256: sha,
	})
}

func (s *Server) authorizeAndroidSandbox(ctx context.Context, mid, kind string) (v1.Machine, error) {
	if s.android == nil || s.androidGuest == nil || !s.mobileFlags.AllowSandbox {
		return v1.Machine{}, errDisabled
	}
	policy, err := s.mobilePolicy.Read(s.mobileFlags)
	if err != nil {
		return v1.Machine{}, errors.Join(errDenied, err)
	}
	if !policy.MayDiscover(mid) {
		return v1.Machine{}, errNotFound
	}
	dev, err := s.android.InspectDevice(ctx, mid)
	if err != nil {
		return v1.Machine{}, err
	}
	if dev.ID != mid || !s.androidDiscoverable(policy, dev) {
		return v1.Machine{}, errNotFound
	}
	if dev.State != machine.Running {
		return v1.Machine{}, errors.New("machine must be running")
	}
	sha, err := s.android.GuestSHA256(dev.Arch)
	if err != nil {
		return v1.Machine{}, errors.Join(errDisabled, err)
	}
	target := mobileauth.SandboxTarget{
		MachineID: dev.ID, BuildFingerprint: dev.BuildFingerprint,
		Transport: dev.Transport, GuestSHA256: sha,
	}
	if err := policy.AuthorizeSandbox(target, kind); err != nil {
		return v1.Machine{}, errors.Join(errDenied, err)
	}
	return androidMachineInfo(dev, kind == "terminal"), nil
}

func (c *computerSession) reauthorizeMobile(ctx context.Context, bound v1.MobileProfile) error {
	err := c.mobileGrant.check(ctx, bound)
	if err != nil && ctx.Err() == nil {
		c.cancel()
	}
	return err
}

func (o mobileOffers) canList(ctx context.Context, c *computerSession, bound v1.MobileProfile, expanded bool) bool {
	if err := c.reauthorizeMobile(ctx, bound); err != nil {
		return false
	}
	if c.mobileGrant.instance != "" && o.instanceFor(bound.PrivilegeTier) != c.mobileGrant.instance {
		c.cancel()
		return false
	}
	if expanded && o.target != c.mobileGrant.target {
		c.cancel()
		return false
	}
	return true
}

func hasInteractiveMobile(profiles []v1.MobileProfile) bool {
	for _, p := range profiles {
		if p.Target == v1.MobileTargetInteractive {
			return true
		}
	}
	return false
}

func emptyMobileDiscovery() v1.MobileDiscovery {
	return v1.MobileDiscovery{Mobiles: []v1.MobileSession{}, Capabilities: []v1.MobileProfile{}}
}

func writeMobileList(w http.ResponseWriter, d v1.MobileDiscovery, expanded bool) {
	if expanded {
		jsonResponse(w, http.StatusOK, d)
		return
	}
	jsonResponse(w, http.StatusOK, map[string]any{"mobiles": d.Mobiles})
}

func (s *Server) listMobiles(w http.ResponseWriter, r *http.Request) {
	expanded, err := parseDiscoveryInclude(r)
	if err != nil {
		desktopFailure(w, err)
		return
	}
	mid := r.PathValue("machine")
	ctx, cancel := context.WithTimeout(r.Context(), computerActionTimeout)
	defer cancel()
	if s.android == nil || !androidMachineID.MatchString(mid) {
		if _, err := s.target(ctx, mid); err != nil {
			desktopFailure(w, err)
			return
		}
		writeMobileList(w, emptyMobileDiscovery(), expanded)
		return
	}
	candidates := s.computerSessions(mid, "mobile")
	offers, err := s.mobileDiscovery(ctx, mid, expanded, nil)
	if err != nil {
		desktopFailure(w, err)
		return
	}
	d := offers.discovery
	for _, c := range candidates {
		if !c.live() {
			continue
		}
		info := c.mobile.Info()
		if !offers.canList(ctx, c, *info.Bound, expanded) {
			continue
		}
		info.Control.Token = ""
		if c.live() {
			d.Mobiles = append(d.Mobiles, info)
		}
	}
	writeMobileList(w, d, expanded)
}

func (s *Server) mobileDiscovery(ctx context.Context, mid string, expanded bool, req *v1.MobileStrictCreate) (mobileOffers, error) {
	o := mobileOffers{discovery: emptyMobileDiscovery()}
	p, err := s.mobilePolicy.Read(s.mobileFlags)
	if err != nil {
		return o, errors.Join(errDenied, err)
	}
	o.policy = p
	if !p.MayDiscover(mid) {
		if req != nil {
			return o, errDenied
		}
		return o, nil
	}
	dev, err := s.android.InspectDevice(ctx, mid)
	if err != nil {
		return o, err
	}
	if dev.ID != mid || (dev.Transport == "tcp" && !s.mobileFlags.AllowInsecureTCP) {
		return o, errNotFound
	}
	o.device = dev
	o.instances = make(map[string]string, 3)
	for _, tier := range []string{v1.MobilePrivilegeADBShell, v1.MobilePrivilegeRoot} {
		uid, ok := android.UIDForPrivilegeTier(tier)
		if ok {
			o.instances[tier] = s.android.InstanceFingerprint(dev, uid)
		}
	}
	if dev.Transport == v1.MobileTransportOnDevice {
		o.instances[v1.MobilePrivilegeAppSandbox] = s.android.InstanceFingerprint(dev, -1)
	}
	if !expanded || dev.State != machine.Running {
		return o, nil
	}
	return o.discover(ctx, s, mid)
}

func (o mobileOffers) discover(ctx context.Context, s *Server, mid string) (mobileOffers, error) {
	p := o.policy
	offers, rawTarget, instance, err := s.android.Discover(ctx, mid, android.DiscoverOptions{
		AllowedPackages:     p.AllowedPackages(mid),
		AllowRoot:           p.AllowsRootDiscovery(mid),
		AllowVirtualDisplay: p.AllowsVirtualDisplay(mid),
		AllowExclusive:      p.AllowsExclusive(mid),
	})
	if err != nil {
		return o, err
	}
	if instance == "" || rawTarget.MachineID != mid {
		return o, nil
	}
	o.rawTarget = rawTarget
	o.target = toMobileAuthTarget(rawTarget)
	o.instance = instance
	current, err := s.mobilePolicy.Read(s.mobileFlags)
	if err != nil {
		return o, errors.Join(errDenied, err)
	}
	now := time.Now()
	o.discovery.Capabilities = current.Filter(o.target, p.Filter(o.target, offers.Capabilities, now), now)
	if hasInteractiveMobile(o.discovery.Capabilities) {
		o.discovery.Displays = offers.Displays
	}
	if len(o.discovery.Capabilities) != 0 {
		o.discovery.Device = offers.Device
	}
	if err := o.discovery.Validate(); err != nil {
		return o, errors.Join(v1.ErrCapabilityUnavailable, err)
	}
	return o, nil
}

func (s *Server) openStrictMobile(w http.ResponseWriter, r *http.Request) {
	var req v1.MobileStrictCreate
	if err := readStrictBody(w, r, v1.ContentDigestHeader, &req); err != nil {
		desktopFailure(w, err)
		return
	}
	mid := r.PathValue("machine")
	if s.android == nil || !androidMachineID.MatchString(mid) {
		desktopFailure(w, errors.Join(machine.ErrMobileNotDelivered, errNotFound))
		return
	}
	var created v1.MobileSession
	started := false
	c, err := s.openComputer(r, mid, "mobile", func(c *computerSession) error {
		return s.startStrictMobile(c, req, &started, &created)
	})
	if err != nil {
		if !started {
			err = errors.Join(machine.ErrMobileNotDelivered, err)
		}
		desktopFailure(w, err)
		return
	}
	s.deliverStrictCreation(w, c, created, machine.ErrMobileEvidenceLost, c.mobile.Invalidate, "mobile")
}

func (s *Server) startStrictMobile(c *computerSession, req v1.MobileStrictCreate, started *bool, created *v1.MobileSession) error {
	if !req.Require.Covers(req.Require) {
		return v1.ErrCapabilityUnavailable
	}
	o, err := s.mobileDiscovery(c.ctx, c.info.MachineID, true, &req)
	if err != nil {
		return err
	}
	if o.instance == "" {
		return v1.ErrCapabilityUnavailable
	}
	instance := o.instanceFor(req.Require.PrivilegeTier)
	if instance == "" {
		return v1.ErrCapabilityUnavailable
	}
	if err := o.policy.Allows(o.target, req.Require, time.Now()); err != nil {
		return errors.Join(errDenied, err)
	}
	if err := o.discovery.Match(req); err != nil {
		return err
	}
	c.mobileGrant = o.mobileGrant
	c.mobileGrant.instance = instance
	opts := machine.StrictMobileOptions{
		Info: c.info, Request: req, Discovery: o.discovery,
		Reauthorize: func(ctx context.Context) error { return c.mobileGrant.check(ctx, req.Require) },
	}
	if err := opts.Reauthorize(c.ctx); err != nil {
		return err
	}
	*started = true
	c.mobile, *created, err = s.android.StartStrictSession(c.ctx, opts, o.device, o.rawTarget)
	if err != nil {
		return err
	}
	return s.checkMobileRegistration(c, o, req, *created)
}

func (s *Server) checkMobileRegistration(c *computerSession, o mobileOffers, req v1.MobileStrictCreate, created v1.MobileSession) error {
	if c.mobile == nil || created.ComputerSession != c.info || req.ValidateSession(created, c.info.MachineID, time.Now()) != nil || o.discovery.ValidateBound(req, created) != nil {
		return v1.ErrCapabilityUnavailable
	}
	current, err := s.mobileDiscovery(c.ctx, c.info.MachineID, true, &req)
	if err != nil {
		return err
	}
	if current.target != o.target || current.instanceFor(req.Require.PrivilegeTier) != c.mobileGrant.instance || current.discovery.Match(req) != nil {
		return machine.ErrMobileEvidenceLost
	}
	if err := c.mobile.Check(c.ctx); err != nil {
		return err
	}
	created.Control.Token = ""
	if !reflect.DeepEqual(created, c.mobile.Info()) || !c.live() {
		return machine.ErrMobileEvidenceLost
	}
	return c.mobileGrant.check(c.ctx, req.Require)
}

func (s *Server) closeMobile(w http.ResponseWriter, r *http.Request) {
	s.closeComputer(w, r, "mobile")
}

type mobileRequest struct {
	*desktopRequest
}

func (s *Server) mobileOperation(run func(*mobileRequest) error) http.HandlerFunc {
	return s.strictOperation("mobile", machine.ErrMobileNotDelivered, func(d *desktopRequest) error {
		return run(&mobileRequest{d})
	})
}

func (m *mobileRequest) watchManual(epoch uint64, token string) {
	if token == "" || m.c.mobile.Info().ControlOwner != "manual" {
		return
	}
	m.watchDisconnect(func() error {
		return m.c.mobile.DisconnectManual(context.Background(), epoch, token)
	})
}

func (m *mobileRequest) observationToken() (string, error) {
	state := m.c.mobile.Info()
	token, err := strictObservationToken(m.r, v1.MobileControlTokenHeader, state.Bound.InputPolicy == v1.MobilePolicyReadOnly)
	if err != nil {
		return "", err
	}
	if token != "" {
		m.watchManual(state.ControlEpoch, token)
	}
	return token, nil
}

func (m *mobileRequest) writeObservation(id, media string, data []byte, frame v1.MobileScreenshotResult) error {
	return m.writeStrictObservation(id, m.c.mobile.CheckObservation, func() {
		setMobileObservationHeaders(m.w, id, frame)
	}, media, data)
}

func setMobileObservationHeaders(w http.ResponseWriter, id string, frame v1.MobileScreenshotResult) {
	h := w.Header()
	if id != "" {
		h.Set(v1.MobileObservationIDHeader, id)
	}
	h.Set(v1.MobileDisplayIDHeader, frame.DisplayID)
	h.Set(v1.MobileWidthHeader, strconv.Itoa(frame.Width))
	h.Set(v1.MobileHeightHeader, strconv.Itoa(frame.Height))
	h.Set(v1.MobileRotationHeader, strconv.Itoa(frame.Rotation))
	if frame.DPI > 0 {
		h.Set(v1.MobileDPIHeader, strconv.Itoa(frame.DPI))
	}
	if frame.ScaleFactor > 0 {
		h.Set(v1.MobileScaleFactorHeader, strconv.FormatFloat(frame.ScaleFactor, 'f', -1, 64))
	}
}

func (m *mobileRequest) screenshot() error {
	values, err := desktopQuery(m.r, "displayId")
	if err != nil {
		return err
	}
	token, err := m.observationToken()
	if err != nil {
		return err
	}
	if id := values.Get("displayId"); id != "" && id != m.c.mobile.Info().DisplayID {
		return errDesktopRequest
	}
	shot, err := m.c.mobile.Screenshot(m.ctx, token, v1.DesktopScreenshotOptions{DisplayID: values.Get("displayId")})
	if err != nil {
		return err
	}
	return m.writeObservation(shot.ObservationID, "image/png", shot.PNG, shot)
}

func (m *mobileRequest) snapshot() error {
	values, err := desktopQuery(m.r, "includeTree", "windowId", "role", "name", "automationId", "maxDepth", "maxElements")
	if err != nil {
		return err
	}
	query, err := parseDesktopElementQuery(values)
	if err != nil || !validStrictTreeQuery(values, query) {
		return errDesktopRequest
	}
	token, err := m.observationToken()
	if err != nil {
		return err
	}
	snapshot, err := m.c.mobile.Snapshot(m.ctx, token, query)
	if err != nil {
		return err
	}
	data, err := v1.EncodeMobileJSON(snapshot)
	if err != nil {
		return err
	}
	frame := v1.MobileScreenshotResult{
		DisplayID: snapshot.DisplayID, Width: snapshot.Width,
		Height: snapshot.Height, Rotation: snapshot.Rotation,
	}
	return m.writeObservation(snapshot.ObservationID, "application/json", data, frame)
}

func (m *mobileRequest) action() error {
	var req v1.MobileStrictAction
	if err := readStrictBody(m.w, m.r, "", &req); err != nil {
		return err
	}
	m.watchManual(req.ExpectedEpoch, req.ControlToken)
	result, err := m.c.mobile.Action(m.ctx, req)
	if err != nil {
		if !errors.Is(err, machine.ErrMobileNotDelivered) {
			return errors.Join(machine.ErrMobileOutcomeUnknown, err)
		}
		return err
	}
	return m.receipt(result)
}

func (m *mobileRequest) transfer() error {
	var req v1.DesktopStrictControl
	if err := readStrictBody(m.w, m.r, mobileauth.AuthorizationHeader, &req); err != nil {
		return err
	}
	m.watchManual(req.ExpectedEpoch, req.ControlToken)
	g := m.c.mobileGrant
	state := m.c.mobile.Info()
	if err := g.policy.AuthorizeControl(g.target, *state.Bound, state.ID, req, m.r.Header.Values(mobileauth.AuthorizationHeader)); err != nil {
		return errors.Join(errDenied, machine.ErrMobileNotDelivered, err, m.c.reauthorizeMobile(m.ctx, *state.Bound))
	}
	grant, err := m.c.mobile.Control(m.ctx, req, true)
	if err != nil {
		return errors.Join(machine.ErrMobileNotDelivered, err)
	}
	if grant.ControlOwner == "manual" {
		m.watchManual(grant.ControlEpoch, grant.Token)
	}
	return m.receipt(grant)
}
