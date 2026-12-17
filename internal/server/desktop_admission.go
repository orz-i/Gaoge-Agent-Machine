package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"reflect"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// Guest support is optional. A legacy desktop label supplies no isolation proof.
type strictGuestBackend interface {
	DiscoverGuestDesktops(context.Context, string) (offers v1.DesktopDiscovery, imageID, workerVersion, instance string, err error)
	StartStrictGuestDesktop(context.Context, machine.StrictDesktopOptions, string) (*machine.StrictDesktopSession, v1.DesktopSession, error)
}

type desktopGrant struct {
	policy   desktopauth.Policy
	target   desktopauth.Target
	instance string
}

func (g desktopGrant) check(ctx context.Context, bound v1.DesktopProfile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := g.policy.Reauthorize(g.target, bound); err != nil {
		return errors.Join(errDenied, err)
	}
	return nil
}

type desktopOffers struct {
	desktopGrant
	discovery v1.DesktopDiscovery
	guest     strictGuestBackend
}

func (s *Server) legacyDesktopAllowed(mid string) bool {
	if mid == "local" && !s.allowHostDesktop {
		return false
	}
	p, err := s.desktopPolicy.Read(s.allowHostDesktop)
	return err == nil && p.AllowsLegacy(mid)
}

func (s *Server) checkLegacySession(c *computerSession) bool {
	if !s.legacyDesktopAllowed(c.info.MachineID) {
		c.cancel()
		return false
	}
	return c.ctx.Err() == nil
}

func (s *Server) checkLegacyTarget(ctx context.Context, c *computerSession) error {
	if !s.checkLegacySession(c) {
		return errDenied
	}
	if mid := c.info.MachineID; mid != "local" {
		state, err := s.desktopMachine(ctx, mid)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || state != machine.Running {
			c.cancel()
			return errNotFound
		}
	}
	return nil
}

func (s *Server) trackDesktop(c *computerSession) {
	if done := c.done(); done != nil {
		go func() {
			select {
			case <-done:
				c.cancel()
			case <-c.ctx.Done():
			}
		}()
	}
	if c.strict == nil && c.mobile == nil && s.desktopPolicySet {
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-c.ctx.Done():
					return
				case <-ticker.C:
					if !s.checkLegacySession(c) {
						return
					}
				}
			}
		}()
	}
}

func parseDiscoveryInclude(r *http.Request) (bool, error) {
	values, err := desktopQuery(r, "include")
	if err != nil || desktopReadRequest(r, "") != nil || len(values) != 0 && values.Get("include") != "capabilities" {
		return false, errDesktopRequest
	}
	return len(values) != 0, nil
}

func (s *Server) listDesktops(w http.ResponseWriter, r *http.Request) {
	expanded, err := parseDiscoveryInclude(r)
	if err != nil {
		desktopFailure(w, err)
		return
	}
	mid := r.PathValue("machine")
	ctx, cancel := context.WithTimeout(r.Context(), computerActionTimeout)
	defer cancel()
	// Never evaluate a newly admitted session against evidence obtained for
	// its predecessor while discovery was in flight.
	candidates := s.computerSessions(mid, "desktop")
	offers, err := s.desktopDiscovery(ctx, mid, expanded, nil)
	if err != nil {
		desktopFailure(w, err)
		return
	}
	d := offers.discovery
	for _, c := range candidates {
		if !c.live() || c.desktop != nil && !s.checkLegacySession(c) {
			continue
		}
		info := desktopSessionInfo(c)
		if c.strict != nil && !offers.canList(ctx, c, *info.Bound, expanded) {
			continue
		}
		if expanded {
			info.Control.Token = ""
		} else {
			info.Bound = nil
		}
		if c.live() {
			d.Desktops = append(d.Desktops, info)
		}
	}
	if expanded {
		jsonResponse(w, http.StatusOK, d)
	} else {
		jsonResponse(w, http.StatusOK, map[string]any{"desktops": d.Desktops})
	}
}

func (o desktopOffers) canList(ctx context.Context, c *computerSession, bound v1.DesktopProfile, expanded bool) bool {
	if err := c.reauthorizeDesktop(ctx, bound); err != nil {
		return false
	}
	if expanded && c.grant.instance != "" && (o.instance != c.grant.instance || o.target != c.grant.target) {
		c.cancel()
		return false
	}
	return true
}

func (c *computerSession) reauthorizeDesktop(ctx context.Context, bound v1.DesktopProfile) error {
	err := c.grant.check(ctx, bound)
	if err != nil && ctx.Err() == nil {
		c.cancel()
	}
	return err
}

// Only local identity is needed here. target("local") also evaluates readiness
// for the full legacy control surface, which may be outside this grant.
func (s *Server) desktopMachine(ctx context.Context, mid string) (v1.State, error) {
	if mid == "local" && s.local != nil {
		return s.local.Info().State, nil
	}
	if s.docker == nil || !resourceID.MatchString(mid) {
		return "", errNotFound
	}
	info, err := s.docker.Inspect(ctx, mid)
	if err != nil {
		return "", err
	}
	if info.ID != mid || info.Backend == "local" {
		return "", errNotFound
	}
	return info.State, nil
}

func (s *Server) desktopDiscovery(ctx context.Context, mid string, expanded bool, req *v1.DesktopStrictCreate) (desktopOffers, error) {
	var o desktopOffers
	o.discovery = v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}, Capabilities: []v1.DesktopProfile{}}
	p, err := s.desktopPolicy.Read(s.allowHostDesktop)
	if err != nil {
		return o, errors.Join(errDenied, err)
	}
	o.policy, o.target.MachineID = p, mid
	if req != nil {
		if err := s.checkDesktopPurpose(p, mid, req.Require); err != nil {
			return o, err
		}
	}
	state, err := s.desktopMachine(ctx, mid)
	if err != nil || !expanded || !p.MayDiscover(mid) || state != machine.Running {
		return o, err
	}
	return o.discover(ctx, s)
}

func (o desktopOffers) discover(ctx context.Context, s *Server) (desktopOffers, error) {
	var offers v1.DesktopDiscovery
	var err error
	mid, p := o.target.MachineID, o.policy
	if mid == "local" {
		offers, err = s.discoverHostDesktops(ctx, p.AllowsInteractive)
	} else if backend, ok := s.docker.(strictGuestBackend); ok {
		o.guest = backend
		o.target.Runtime = s.containerRuntime
		offers, o.target.ImageID, o.target.WorkerVersion, o.instance, err = backend.DiscoverGuestDesktops(ctx, mid)
		if o.instance == "" {
			offers = v1.DesktopDiscovery{}
		}
	}
	if err != nil {
		return o, err
	}
	// Recheck after platform I/O. Only publish the intersection of grants
	// from before and after discovery, one driver candidate at a time.
	current, err := s.desktopPolicy.Read(s.allowHostDesktop)
	if err != nil {
		return o, errors.Join(errDenied, err)
	}
	o.discovery.Capabilities = current.Filter(o.target, p.Filter(o.target, offers.Capabilities))
	if mid == "local" && len(o.discovery.Capabilities) != 0 {
		o.discovery.Displays = offers.Displays
	}
	if err := o.discovery.Validate(); err != nil {
		return o, errors.Join(v1.ErrCapabilityUnavailable, err)
	}
	return o, nil
}

func (s *Server) checkDesktopPurpose(p desktopauth.Policy, mid string, require v1.DesktopProfile) error {
	if !s.desktopPolicySet || (mid == "local") != (require.Target == v1.DesktopTargetInteractive) || !require.Covers(require) {
		return v1.ErrCapabilityUnavailable
	}
	if !p.MayDiscover(mid) || mid == "local" && !p.AllowsInteractive(require.InputPolicy) {
		return errDenied
	}
	return nil
}

func (s *Server) openStrictDesktop(w http.ResponseWriter, r *http.Request) {
	var req v1.DesktopStrictCreate
	if err := readDesktopBody(w, r, &req); err != nil {
		desktopFailure(w, err)
		return
	}
	var created v1.DesktopSession // The initial token is never stored on computerSession.
	started := false
	c, err := s.openComputer(r, r.PathValue("machine"), "desktop", func(c *computerSession) error {
		o, err := s.desktopDiscovery(c.ctx, c.info.MachineID, true, &req)
		if err != nil {
			return err
		}
		if (o.instance != "" || o.target.MachineID == "local") && !o.policy.Allows(o.target, req.Require) {
			return errDenied
		}
		if err := o.discovery.Match(req); err != nil {
			return err
		}
		c.grant = o.desktopGrant
		opts := machine.StrictDesktopOptions{
			Info: c.info, Request: req, Discovery: o.discovery,
			Reauthorize: func(ctx context.Context) error { return c.grant.check(ctx, req.Require) },
		}
		if err := opts.Reauthorize(c.ctx); err != nil {
			return err
		}
		started = true
		if o.guest != nil {
			c.strict, created, err = o.guest.StartStrictGuestDesktop(c.ctx, opts, o.instance)
		} else {
			c.strict, created, err = s.startStrictHostDesktop(c.ctx, opts)
		}
		if err != nil {
			return err
		}
		return s.checkDesktopRegistration(c, o, req, created)
	})
	if err != nil {
		if !started {
			err = errors.Join(machine.ErrDesktopNotDelivered, err)
		}
		desktopFailure(w, err)
		return
	}
	s.deliverStrictCreation(w, c, created, machine.ErrDesktopEvidenceLost, c.strict.Invalidate, "desktop")
}

func (s *Server) deliverStrictCreation(w http.ResponseWriter, c *computerSession, created any, evidenceLost error, invalidate func(error), kind string) {
	if err := writeDesktopCreation(w, created); err != nil {
		// The status may already be committed. Keep the transport cause on
		// this session and collect any separate teardown error for Close.
		log.Printf("GAM: failed to deliver %s creation response", kind)
		invalidate(errors.Join(evidenceLost, err))
		c.cancel()
		s.retireComputer(c)
	}
}

func writeDesktopCreation(w http.ResponseWriter, created any) error {
	data, err := v1.EncodeDesktopJSON(created)
	if err != nil {
		desktopFailure(w, errors.Join(machine.ErrDesktopOutcomeUnknown, err))
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	if err := writeDesktopBody(w, append(data, '\n')); err != nil {
		return err
	}
	return flushDesktopResponse(w)
}

func (s *Server) checkDesktopRegistration(c *computerSession, o desktopOffers, req v1.DesktopStrictCreate, created v1.DesktopSession) error {
	if c.strict == nil || created.ComputerSession != c.info || req.ValidateSession(created, c.info.MachineID, time.Now()) != nil || o.discovery.ValidateBound(req, created) != nil {
		return v1.ErrCapabilityUnavailable
	}
	if o.guest != nil {
		current, err := s.desktopDiscovery(c.ctx, c.info.MachineID, true, &req)
		if err != nil {
			return err
		}
		if current.target != o.target || current.instance != o.instance || current.discovery.Match(req) != nil {
			return machine.ErrDesktopEvidenceLost
		}
	}
	if err := c.strict.Check(c.ctx); err != nil {
		return err
	}
	created.Control.Token = ""
	if !reflect.DeepEqual(created, c.strict.Info()) || !c.live() {
		return machine.ErrDesktopEvidenceLost
	}
	return c.grant.check(c.ctx, req.Require)
}
