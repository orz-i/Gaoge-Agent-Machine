package mobileauth

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
	"unicode"
	"unicode/utf8"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
)

const (
	AuthorizationHeader = "X-Mobile-Control-Authorization"
	ControlDomain       = "gam.mobile.control.v1"
)

type RuntimeFlags struct {
	AllowRoot             bool
	AllowDeviceOwner      bool
	AllowSystemPrivileged bool
	AllowInsecureTCP      bool
	AllowVirtualDisplay   bool
	AllowSandbox          bool
}

type Target struct {
	MachineID        string `json:"machineId"`
	BuildFingerprint string `json:"buildFingerprint"`
	WorkerVersion    string `json:"workerVersion"`
	WorkerSHA256     string `json:"workerSha256"`
	Transport        string `json:"transport"`
}

type mobileGrant struct {
	Target
	AllowInsecureTCP    bool             `json:"allowInsecureTcp,omitempty"`
	AllowVirtualDisplay bool             `json:"allowVirtualDisplay,omitempty"`
	Exclusive           bool             `json:"exclusive,omitempty"`
	AllowFiles          bool             `json:"allowFiles,omitempty"`
	AllowTerminal       bool             `json:"allowTerminal,omitempty"`
	AllowOperations     bool             `json:"allowOperations,omitempty"`
	GuestSHA256         string           `json:"guestSha256,omitempty"`
	ExpiresAt           string           `json:"expiresAt"`
	Accepted            v1.MobileProfile `json:"accepted"`
	expires             time.Time
}

type document struct {
	Version           int           `json:"version"`
	OperatorPublicKey *string       `json:"operatorPublicKey,omitempty"`
	Devices           []mobileGrant `json:"devices"`
}

// Source pins a policy file through desktopauth's hardened file reader. An
// omitted path is intentionally unconfigured and always denies mobile access.
type Source struct {
	inner      desktopauth.Source
	configured bool
}

// Policy is a decoded snapshot. It carries the flags used to evaluate grants;
// reauthorization reads a fresh snapshot from the same pinned source.
type Policy struct {
	source   Source
	flags    RuntimeFlags
	devices  []mobileGrant
	operator ed25519.PublicKey
}

var (
	mobileMachineID = regexp.MustCompile(`^android-[0-9a-f]{64}$`)
	mobileSHA256    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

func Open(path, workspace string) (Source, error) {
	if path == "" {
		return Source{}, nil
	}
	inner, err := desktopauth.OpenPrivateFile(path, workspace)
	if err != nil {
		return Source{}, err
	}
	source := Source{inner: inner, configured: true}
	if _, err := source.Read(RuntimeFlags{}); err != nil {
		return Source{}, err
	}
	return source, nil
}

func (s Source) Configured() bool { return s.configured }

func (s Source) Read(flags RuntimeFlags) (Policy, error) {
	if !s.configured {
		return Policy{}, nil
	}
	data, err := s.inner.ReadRaw()
	if err != nil {
		return Policy{}, fmt.Errorf("read mobile policy: %w", err)
	}
	p, err := decodePolicy(data, flags)
	if err != nil {
		return Policy{}, fmt.Errorf("invalid mobile policy: %w", err)
	}
	p.source = s
	p.flags = flags
	return p, nil
}

func decodePolicy(data []byte, flags RuntimeFlags) (Policy, error) {
	var doc document
	if err := v1.DecodeDesktopJSON(data, &doc); err != nil {
		return Policy{}, err
	}
	if doc.Version != 1 {
		return Policy{}, errors.New("expected mobile policy version 1")
	}
	if err := doc.validate(); err != nil {
		return Policy{}, err
	}
	operator, err := doc.operatorKey()
	if err != nil {
		return Policy{}, err
	}
	return Policy{flags: flags, devices: doc.Devices, operator: operator}, nil
}

func (d document) validate() error {
	type grantID struct {
		machineID     string
		privilegeTier string
		target        string
		inputPolicy   string
	}
	seen := make(map[grantID]bool, len(d.Devices))
	for i := range d.Devices {
		grant := &d.Devices[i]
		if err := grant.validate(); err != nil {
			return fmt.Errorf("devices[%d]: %w", i, err)
		}
		id := grantID{grant.MachineID, grant.Accepted.PrivilegeTier, grant.Accepted.Target, grant.Accepted.InputPolicy}
		if seen[id] {
			return errors.New("repeated mobile grant")
		}
		seen[id] = true
	}
	return nil
}

func (d document) operatorKey() (ed25519.PublicKey, error) {
	if d.OperatorPublicKey == nil {
		for _, grant := range d.Devices {
			if grant.Accepted.InputPolicy != v1.MobilePolicyReadOnly {
				return nil, errors.New("writable mobile grants require operatorPublicKey")
			}
		}
		return nil, nil
	}
	return desktopauth.ParseOperatorPublicKey(*d.OperatorPublicKey)
}

func (g *mobileGrant) validate() error {
	if err := g.Validate(); err != nil {
		return err
	}
	if g.GuestSHA256 != "" && !mobileSHA256.MatchString(g.GuestSHA256) {
		return errors.New("invalid guestSha256")
	}
	if (g.AllowFiles || g.AllowTerminal || g.AllowOperations) && !mobileSHA256.MatchString(g.GuestSHA256) {
		return errors.New("sandbox grants require guestSha256")
	}
	if !g.Accepted.Covers(g.Accepted) {
		return errors.New("accepted mobile profile is not supported")
	}
	if g.Accepted.InputPolicy != v1.MobilePolicyReadOnly && len(g.Accepted.AllowedPackages) == 0 {
		return errors.New("writable mobile grants require allowedPackages")
	}
	expires, err := v1.ParseDesktopExpiry(g.ExpiresAt)
	if err != nil {
		var parseErr *time.ParseError
		if !errors.As(err, &parseErr) {
			return errors.New("expiresAt must be an RFC 3339 timestamp")
		}
		return fmt.Errorf("expiresAt: %w", err)
	}
	g.expires = expires
	return nil
}

func (t Target) Validate() error {
	if !mobileMachineID.MatchString(t.MachineID) || !validTargetText(t.BuildFingerprint, 256) || !validTargetText(t.WorkerVersion, 256) || !mobileSHA256.MatchString(t.WorkerSHA256) {
		return errors.New("invalid mobile target identity")
	}
	if !validMobileTransport(t.Transport) {
		return errors.New("invalid mobile transport")
	}
	return nil
}

func validTargetText(text string, limit int) bool {
	if text == "" || len(text) > limit || !utf8.ValidString(text) {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validMobileTransport(transport string) bool {
	switch transport {
	case "usb", "tls_mdns", "emulator", "tcp", v1.MobileTransportOnDevice:
		return true
	default:
		return false
	}
}

func (p Policy) MayDiscover(machineID string) bool {
	now := time.Now()
	for _, grant := range p.devices {
		if grant.MachineID == machineID && p.permitted(grant) && now.Before(grant.expires) {
			return true
		}
	}
	return false
}

// AllowsRootDiscovery reports whether an active root grant permits discovery.
func (p Policy) AllowsRootDiscovery(machineID string) bool {
	if !p.flags.AllowRoot {
		return false
	}
	return p.hasActiveGrant(func(grant mobileGrant) bool {
		return grant.MachineID == machineID && grant.Accepted.PrivilegeTier == v1.MobilePrivilegeRoot
	})
}

// AllowsVirtualDisplay reports whether an active grant permits a shared managed display.
func (p Policy) AllowsVirtualDisplay(machineID string) bool {
	if !p.flags.AllowVirtualDisplay {
		return false
	}
	return p.hasActiveGrant(func(grant mobileGrant) bool {
		return grant.MachineID == machineID && grant.Accepted.Target == v1.MobileTargetManaged && grant.Accepted.InputPolicy == v1.MobilePolicyShared
	})
}

// AllowsExclusive reports whether an active grant attests an exclusive managed target.
func (p Policy) AllowsExclusive(machineID string) bool {
	return p.hasActiveGrant(func(grant mobileGrant) bool {
		return grant.MachineID == machineID && grant.Accepted.Target == v1.MobileTargetManaged && grant.Accepted.InputPolicy == v1.MobilePolicyIsolated && grant.Exclusive
	})
}

func (p Policy) hasActiveGrant(match func(mobileGrant) bool) bool {
	now := time.Now()
	for _, grant := range p.devices {
		if match(grant) && p.permitted(grant) && now.Before(grant.expires) {
			return true
		}
	}
	return false
}

// AllowedPackages returns the deduplicated sorted union of allowed packages
// across active, runtime-permitted grants for machineID so drivers can build
// complete candidate profiles before Filter narrows each offer to its grant.
func (p Policy) AllowedPackages(machineID string) []string {
	now := time.Now()
	var packages []string
	for _, grant := range p.devices {
		if grant.MachineID != machineID || !p.permitted(grant) || !now.Before(grant.expires) {
			continue
		}
		for _, pkg := range grant.Accepted.AllowedPackages {
			if !slices.Contains(packages, pkg) {
				packages = append(packages, pkg)
			}
		}
	}
	slices.Sort(packages)
	return packages
}

func (p Policy) permitted(grant mobileGrant) bool {
	switch grant.Accepted.PrivilegeTier {
	case v1.MobilePrivilegeRoot:
		if !p.flags.AllowRoot {
			return false
		}
	case v1.MobilePrivilegeDeviceOwner:
		if !p.flags.AllowDeviceOwner {
			return false
		}
	case v1.MobilePrivilegeSystemPrivileged:
		if !p.flags.AllowSystemPrivileged {
			return false
		}
	}
	if grant.Accepted.Target == v1.MobileTargetManaged {
		switch grant.Accepted.InputPolicy {
		case v1.MobilePolicyShared:
			if !p.flags.AllowVirtualDisplay || !grant.AllowVirtualDisplay {
				return false
			}
		case v1.MobilePolicyIsolated:
			if !grant.Exclusive {
				return false
			}
		}
	}
	return grant.Transport != "tcp" || p.flags.AllowInsecureTCP && grant.AllowInsecureTCP
}

// SandboxAccess lists the sandbox capabilities granted to one target.
type SandboxAccess struct {
	Files      bool
	Terminal   bool
	Operations bool
}

// SandboxTarget identifies an Android target and its attested guest.
type SandboxTarget struct {
	MachineID        string
	BuildFingerprint string
	Transport        string
	GuestSHA256      string
}

// Validate checks the identity fields used to match sandbox grants.
func (t SandboxTarget) Validate() error {
	if !mobileMachineID.MatchString(t.MachineID) || !validTargetText(t.BuildFingerprint, 256) || !mobileSHA256.MatchString(t.GuestSHA256) {
		return errors.New("invalid mobile sandbox target identity")
	}
	if !validMobileTransport(t.Transport) {
		return errors.New("invalid mobile transport")
	}
	return nil
}

// SandboxFor combines active sandbox grants that match the exact target.
func (p Policy) SandboxFor(target SandboxTarget) SandboxAccess {
	if !p.flags.AllowSandbox || target.Validate() != nil {
		return SandboxAccess{}
	}
	now := time.Now()
	access := SandboxAccess{}
	for _, grant := range p.devices {
		if grant.MachineID != target.MachineID || grant.BuildFingerprint != target.BuildFingerprint || grant.Transport != target.Transport || grant.GuestSHA256 != target.GuestSHA256 || !p.permitted(grant) || !now.Before(grant.expires) {
			continue
		}
		access.Files = access.Files || grant.AllowFiles
		access.Terminal = access.Terminal || grant.AllowTerminal
		access.Operations = access.Operations || grant.AllowOperations
	}
	return access
}

func (p Policy) scope(target Target, profile v1.MobileProfile, now time.Time) (v1.MobileProfile, bool) {
	for _, grant := range p.devices {
		if grant.Target == target && p.permitted(grant) && now.Before(grant.expires) && grant.Accepted.Target == profile.Target && grant.Accepted.InputPolicy == profile.InputPolicy && grant.Accepted.PrivilegeTier == profile.PrivilegeTier {
			return grant.Accepted, true
		}
	}
	return v1.MobileProfile{}, false
}

func cloneMobileProfile(profile v1.MobileProfile) v1.MobileProfile {
	profile.AllowedPackages = slices.Clone(profile.AllowedPackages)
	profile.Observations = slices.Clone(profile.Observations)
	profile.Actions = slices.Clone(profile.Actions)
	return profile
}

func intersectMobilePackages(offered, accepted []string) []string {
	if len(offered) == 0 {
		return slices.Clone(accepted)
	}
	if len(accepted) == 0 {
		return slices.Clone(offered)
	}
	result := make([]string, 0, len(offered))
	for _, item := range offered {
		if slices.Contains(accepted, item) {
			result = append(result, item)
		}
	}
	return result
}

func (p Policy) allowed(target Target, profile v1.MobileProfile, now time.Time) bool {
	scope, ok := p.scope(target, profile, now)
	return ok && scope.Covers(profile)
}

func (p Policy) filterProfile(scope, offer v1.MobileProfile) (v1.MobileProfile, bool) {
	result := cloneMobileProfile(offer)
	result.Observations = intersectMobile(offer.Observations, scope.Observations)
	result.Actions = intersectMobile(offer.Actions, scope.Actions)
	result.AllowedPackages = intersectMobilePackages(offer.AllowedPackages, scope.AllowedPackages)
	if !result.Covers(result) || !scope.Covers(result) {
		return v1.MobileProfile{}, false
	}
	return result, true
}

func intersectMobile[T comparable](offered, accepted []T) []T {
	return slices.DeleteFunc(slices.Clone(offered), func(item T) bool { return !slices.Contains(accepted, item) })
}

func (p Policy) Filter(target Target, offers []v1.MobileProfile, now time.Time) []v1.MobileProfile {
	allowed := make([]v1.MobileProfile, 0, len(offers))
	for _, offer := range offers {
		if !offer.Covers(offer) {
			continue
		}
		scope, ok := p.scope(target, offer, now)
		if !ok {
			continue
		}
		if filtered, ok := p.filterProfile(scope, offer); ok {
			allowed = append(allowed, filtered)
		}
	}
	return allowed
}

func (p Policy) Allows(target Target, require v1.MobileProfile, now time.Time) error {
	if !p.allowed(target, require, now) {
		return errors.New("mobile grant unavailable or expired")
	}
	return nil
}

func (p Policy) reauthorizeAt(target Target, bound v1.MobileProfile, now time.Time) error {
	if !p.allowed(target, bound, now) {
		return errors.New("mobile grant revoked or expired")
	}
	return nil
}

func (p Policy) operatorKeyEqual(other Policy) bool {
	return p.operator.Equal(other.operator)
}

func (p Policy) hasWritable(bound v1.MobileProfile) bool {
	return bound.InputPolicy != v1.MobilePolicyReadOnly
}
