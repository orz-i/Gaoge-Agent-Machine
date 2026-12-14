package desktopauth

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Target is established by the target GAM. For host desktops only MachineID
// ("local") is set. Never populate these fields from a client or an image tag.
type Target struct {
	MachineID     string `json:"machineId"`
	Runtime       string `json:"runtime"`
	ImageID       string `json:"imageId"`
	WorkerVersion string `json:"workerVersion"`
}

type managedGrant struct {
	Target
	Accepted  v1.DesktopProfile `json:"accepted"`
	ExpiresAt string            `json:"expiresAt"`
	expires   time.Time
}

type document struct {
	Version           int            `json:"version"`
	OperatorPublicKey *string        `json:"operatorPublicKey,omitempty"`
	Interactive       []string       `json:"interactive,omitempty"`
	LegacyMachines    []string       `json:"legacyMachines,omitempty"`
	Managed           []managedGrant `json:"managed,omitempty"`
}

// Policy is a snapshot for discovery or admission. Reauthorize and
// AuthorizeControl also read the current file. The zero value denies all uses.
type Policy struct {
	source      Source
	allowHost   bool
	interactive []string
	legacy      []string
	managed     []managedGrant
	operator    ed25519.PublicKey
}

var (
	contentID = regexp.MustCompile(`^[0-9a-f]{64}$`)
	versionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:+-]{0,127}$`)
)

func decodePolicy(data []byte, allowHost bool) (Policy, error) {
	var doc document
	if err := v1.DecodeDesktopJSON(data, &doc); err != nil {
		return Policy{}, err
	}
	if doc.Version != 1 {
		return Policy{}, errors.New("expected desktop policy version 1")
	}
	if err := doc.validateGrants(); err != nil {
		return Policy{}, err
	}
	operator, err := doc.operatorKey()
	if err != nil {
		return Policy{}, err
	}
	return Policy{
		allowHost: allowHost, interactive: doc.Interactive, legacy: doc.LegacyMachines,
		managed: doc.Managed, operator: operator,
	}, nil
}

func (d document) operatorKey() (ed25519.PublicKey, error) {
	if d.OperatorPublicKey == nil {
		if len(d.Managed) > 0 || slices.Contains(d.Interactive, v1.DesktopPolicyTargeted) || slices.Contains(d.Interactive, v1.DesktopPolicyShared) {
			return nil, errors.New("writable negotiated desktops require operatorPublicKey")
		}
		return nil, nil
	}
	key, err := base64.StdEncoding.Strict().DecodeString(*d.OperatorPublicKey)
	if err != nil || !validPublicKey(key) || base64.StdEncoding.EncodeToString(key) != *d.OperatorPublicKey {
		return nil, errors.New("operatorPublicKey must be a base64 Ed25519 public key")
	}
	return key, nil
}

func (d document) validateGrants() error {
	for i, name := range d.Interactive {
		if slices.Contains(d.Interactive[:i], name) || !interactivePolicy(name) {
			return errors.New("unknown or repeated interactive desktop policy")
		}
	}
	legacy := make(map[string]bool)
	for _, id := range d.LegacyMachines {
		if legacy[id] || id != "local" && !contentID.MatchString(id) {
			return errors.New("invalid or repeated legacy desktop machine")
		}
		legacy[id] = true
	}
	type grantID struct {
		Target
		app string
	}
	seen := make(map[grantID]bool)
	for i := range d.Managed {
		g := &d.Managed[i]
		if err := g.validate(); err != nil {
			return fmt.Errorf("managed[%d]: %w", i, err)
		}
		id := grantID{g.Target, g.Accepted.AppID}
		if seen[id] {
			return errors.New("repeated managed desktop grant")
		}
		seen[id] = true
	}
	return nil
}

func interactivePolicy(name string) bool {
	return name == v1.DesktopPolicyReadOnly || name == v1.DesktopPolicyTargeted || name == v1.DesktopPolicyShared
}

func (g *managedGrant) validate() error {
	if !contentID.MatchString(g.MachineID) || (g.Runtime != "docker" && g.Runtime != "wslc") {
		return errors.New("expected full machineId and docker or wslc runtime")
	}
	digest, ok := strings.CutPrefix(g.ImageID, "sha256:")
	if !ok || !contentID.MatchString(digest) || !versionID.MatchString(g.WorkerVersion) {
		return errors.New("expected sha256 imageId and exact workerVersion")
	}
	if g.Accepted.Target != v1.DesktopTargetManaged || !g.Accepted.Covers(g.Accepted) {
		return errors.New("expected one accepted managed isolated profile")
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
