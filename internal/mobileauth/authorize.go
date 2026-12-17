package mobileauth

import (
	"crypto/ed25519"
	"errors"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
)

// Reauthorize checks an admitted session against both its original grant and
// the current policy. A replacement policy cannot extend the original grant,
// and writable sessions cannot survive operator key rotation.
func (p Policy) Reauthorize(target Target, bound v1.MobileProfile) error {
	now := time.Now()
	if err := p.reauthorizeAt(target, bound, now); err != nil {
		return err
	}
	current, err := p.source.Read(p.flags)
	if err != nil {
		return err
	}
	if err := current.reauthorizeAt(target, bound, now); err != nil {
		return err
	}
	if p.hasWritable(bound) && !p.operatorKeyEqual(current) {
		return errors.New("mobile operator changed")
	}
	return nil
}

// AuthorizeControl checks the current policy and operator approval together.
// Live token and epoch checks remain the caller's atomic lease responsibility.
func (p Policy) AuthorizeControl(target Target, bound v1.MobileProfile, sessionID string, req v1.DesktopStrictControl, values []string) error {
	if err := req.ValidateForMobile(bound); err != nil {
		return err
	}
	if err := p.Reauthorize(target, bound); err != nil {
		return err
	}
	return desktopauth.VerifyControlWithDomain(ControlDomain, p.operator, target.MachineID, sessionID, req.Owner, req.ExpectedEpoch, values)
}

// AuthorizeSandbox checks both the original and current policy snapshots.
func (p Policy) AuthorizeSandbox(target SandboxTarget, kind string) error {
	current, err := p.source.Read(p.flags)
	if err != nil {
		return err
	}
	if !sandboxAllows(p.SandboxFor(target), kind) || !sandboxAllows(current.SandboxFor(target), kind) {
		return errors.New("sandbox grant revoked or unavailable")
	}
	return nil
}

func sandboxAllows(access SandboxAccess, kind string) bool {
	switch kind {
	case "files":
		return access.Files
	case "terminal":
		return access.Terminal
	case "operations":
		return access.Operations
	default:
		return false
	}
}

func SignControl(privateKey ed25519.PrivateKey, machineID, sessionID, owner string, epoch uint64) (string, error) {
	return desktopauth.SignControlWithDomain(ControlDomain, privateKey, machineID, sessionID, owner, epoch)
}
