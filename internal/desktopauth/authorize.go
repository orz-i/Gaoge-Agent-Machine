package desktopauth

import (
	"errors"
	"slices"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// AllowsLegacy gates the original protocol in addition to its existing backend
// and readiness checks. A legacy grant permits the full old control surface.
func (p Policy) AllowsLegacy(machineID string) bool {
	if machineID == "local" {
		if !p.allowHost {
			return false
		}
	} else if !contentID.MatchString(machineID) {
		return false
	}
	return p.source.compat || slices.Contains(p.legacy, machineID)
}

// MayDiscover is a preflight before querying any platform, especially host
// readiness. It never authorizes publishing a capability or starting a session.
func (p Policy) MayDiscover(machineID string) bool {
	if machineID == "local" {
		return p.allowHost && len(p.interactive) > 0
	}
	for _, g := range p.managed {
		if g.MachineID == machineID && time.Now().Before(g.expires) {
			return true
		}
	}
	return false
}

// AllowsInteractive gates purpose-specific readiness checks on the local host.
func (p Policy) AllowsInteractive(inputPolicy string) bool {
	return p.allowHost && slices.Contains(p.interactive, inputPolicy)
}

// Allows checks an exact requirement or binding against one grant. The driver
// must separately attest the live instance, exclusive domain and app identity.
func (p Policy) Allows(target Target, profile v1.DesktopProfile) bool {
	scope, ok := p.scope(target, profile)
	return ok && scope.Covers(profile)
}

// Reauthorize checks an admitted session against both its original grant and
// the current file. A new operator must not inherit outstanding manual leases.
// Use the initial Policy throughout the session, with trusted driver evidence.
func (p Policy) Reauthorize(target Target, bound v1.DesktopProfile) error {
	current, err := p.source.Read(p.allowHost)
	if err != nil {
		return err
	}
	if !p.Allows(target, bound) || !current.Allows(target, bound) {
		return errors.New("desktop grant revoked or expired")
	}
	if bound.InputPolicy != v1.DesktopPolicyReadOnly && !p.operator.Equal(current.operator) {
		return errors.New("desktop operator changed")
	}
	return nil
}

func (p Policy) scope(target Target, profile v1.DesktopProfile) (v1.DesktopProfile, bool) {
	if profile.Target == v1.DesktopTargetInteractive {
		return profile, target == (Target{MachineID: "local"}) && p.AllowsInteractive(profile.InputPolicy)
	}
	for _, g := range p.managed {
		if g.Target == target && g.Accepted.AppID == profile.AppID && time.Now().Before(g.expires) {
			return g.Accepted, true
		}
	}
	return v1.DesktopProfile{}, false
}

// Filter intersects each independently proven driver offer with one grant.
// Never combine observations or actions from different candidates.
func (p Policy) Filter(target Target, offers []v1.DesktopProfile) []v1.DesktopProfile {
	allowed := make([]v1.DesktopProfile, 0, len(offers))
	for _, offer := range offers {
		scope, ok := p.scope(target, offer)
		if !ok || !offer.Covers(offer) {
			continue
		}
		offer.Observations = intersection(offer.Observations, scope.Observations)
		offer.Actions = intersection(offer.Actions, scope.Actions)
		if scope.Covers(offer) {
			allowed = append(allowed, offer)
		}
	}
	return allowed
}

func intersection[T comparable](offered, accepted []T) []T {
	result := make([]T, 0, len(offered))
	for _, item := range offered {
		if slices.Contains(accepted, item) {
			result = append(result, item)
		}
	}
	return result
}

// AuthorizeControl checks the current policy and operator approval together.
// The lease must still check the live epoch and token and rotate both on every
// successful transfer, including a manual reclaim.
func (p Policy) AuthorizeControl(target Target, bound v1.DesktopProfile, sessionID string, req v1.DesktopStrictControl, values []string) error {
	if err := req.ValidateFor(bound); err != nil {
		return err
	}
	if err := p.Reauthorize(target, bound); err != nil {
		return err
	}
	return VerifyControl(p.operator, target.MachineID, sessionID, req.Owner, req.ExpectedEpoch, values)
}
