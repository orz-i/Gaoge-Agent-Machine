package androidnode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/android"
)

var _ server.AndroidBackend = (*Backend)(nil)

type Backend struct {
	cfg       Config
	mu        sync.RWMutex
	readiness Readiness
	dial      func(context.Context, string, string) (net.Conn, error)
}

func NewBackend(cfg Config) *Backend {
	var dialer net.Dialer
	return &Backend{
		cfg:       cfg,
		readiness: cfg.Readiness,
		dial:      dialer.DialContext,
	}
}

func (b *Backend) UpdateReadiness(r Readiness) {
	b.mu.Lock()
	b.readiness = r
	b.mu.Unlock()
}

func (b *Backend) currentReadiness() Readiness {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.readiness
}

func (b *Backend) deviceInfo() android.DeviceInfo {
	id := b.cfg.Identity
	state := v1.Stopped
	if b.currentReadiness().AccessibilityReady {
		state = v1.Running
	}
	return android.DeviceInfo{
		ID:               id.MachineID,
		Transport:        v1.MobileTransportOnDevice,
		Arch:             id.Arch,
		Model:            id.Model,
		OSVersion:        id.OSVersion,
		SDKInt:           id.SDKInt,
		BuildFingerprint: id.BuildFingerprint,
		SecurityPatch:    id.SecurityPatch,
		BootID:           id.BootID,
		SerialSuffix:     id.SerialSuffix,
		State:            state,
	}
}

func (b *Backend) ListDevices(ctx context.Context) ([]android.DeviceInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return []android.DeviceInfo{b.deviceInfo()}, nil
}

func (b *Backend) InspectDevice(ctx context.Context, id string) (android.DeviceInfo, error) {
	if err := ctx.Err(); err != nil {
		return android.DeviceInfo{}, err
	}
	if id != b.cfg.Identity.MachineID {
		return android.DeviceInfo{}, os.ErrNotExist
	}
	return b.deviceInfo(), nil
}

func (b *Backend) InstanceFingerprint(dev android.DeviceInfo, uid int) string {
	if uid < 0 {
		uid = b.cfg.Identity.UID
	}
	value := strings.Join([]string{
		dev.BootID,
		dev.BuildFingerprint,
		dev.SecurityPatch,
		dev.TransportID,
		b.cfg.Identity.WorkerSHA256,
		strconv.Itoa(uid),
	}, "\n")
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:])
}

func (b *Backend) GuestSHA256(string) (string, error) {
	return "", os.ErrNotExist
}

func (b *Backend) Discover(ctx context.Context, machineID string, opts android.DiscoverOptions) (v1.MobileDiscovery, android.DeviceTarget, string, error) {
	dev, err := b.InspectDevice(ctx, machineID)
	if err != nil {
		return v1.MobileDiscovery{}, android.DeviceTarget{}, "", err
	}
	r := b.currentReadiness()
	if !r.AccessibilityReady {
		return v1.MobileDiscovery{}, android.DeviceTarget{}, "", errors.New("android accessibility service is not enabled")
	}
	if r.DisplayWidth <= 0 || r.DisplayHeight <= 0 {
		return v1.MobileDiscovery{}, android.DeviceTarget{}, "", errors.New("android display geometry unavailable")
	}
	observations := []string{v1.MobileObservationWindows, v1.MobileObservationTree}
	if r.CanScreenshot {
		observations = []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows, v1.MobileObservationTree}
	}
	display := v1.MobileDisplay{
		ID:          "0",
		Name:        "Built-in Screen",
		Primary:     true,
		Width:       r.DisplayWidth,
		Height:      r.DisplayHeight,
		Rotation:    r.DisplayRotation,
		DPI:         r.DisplayDPI,
		ScaleFactor: float64(r.DisplayDPI) / 160,
	}
	offers := v1.MobileDiscovery{
		Mobiles:      []v1.MobileSession{},
		Capabilities: appSandboxProfiles(observations, r.CanScreenshot, opts.AllowedPackages),
		Displays:     []v1.MobileDisplay{display},
		Device: &v1.MobileDeviceInfo{
			Platform:     "android",
			Model:        dev.Model,
			OSVersion:    dev.OSVersion,
			SDKInt:       dev.SDKInt,
			Transport:    dev.Transport,
			SerialSuffix: dev.SerialSuffix,
		},
	}
	return offers, b.expectedTarget(), b.InstanceFingerprint(dev, -1), nil
}

func (b *Backend) expectedTarget() android.DeviceTarget {
	id := b.cfg.Identity
	return android.DeviceTarget{
		MachineID:        id.MachineID,
		BuildFingerprint: id.BuildFingerprint,
		WorkerVersion:    id.WorkerVersion,
		WorkerSHA256:     id.WorkerSHA256,
		Transport:        v1.MobileTransportOnDevice,
	}
}

func appSandboxProfiles(observations []string, canScreenshot bool, allowedPackages []string) []v1.MobileProfile {
	profiles := []v1.MobileProfile{{
		Target:        v1.MobileTargetInteractive,
		InputPolicy:   v1.MobilePolicyReadOnly,
		PrivilegeTier: v1.MobilePrivilegeAppSandbox,
		Observations:  slices.Clone(observations),
		Actions:       []v1.MobileActionSpec{},
	}}
	if len(allowedPackages) == 0 {
		return profiles
	}
	sharedActions := make([]v1.MobileActionSpec, 0, 8)
	if canScreenshot {
		sharedActions = append(sharedActions,
			v1.MobileActionSpec{Kind: "tap", CoordSpace: "frame"},
			v1.MobileActionSpec{Kind: "long_press", CoordSpace: "frame"},
			v1.MobileActionSpec{Kind: "swipe", CoordSpace: "frame"},
		)
	}
	sharedActions = append(sharedActions,
		v1.MobileActionSpec{Kind: "type", TextChannel: v1.MobileTextChannelAccessibility},
		v1.MobileActionSpec{Kind: "key", Key: "back"},
		v1.MobileActionSpec{Kind: "key", Key: "home"},
		v1.MobileActionSpec{Kind: "key", Key: "recents"},
		v1.MobileActionSpec{Kind: "launch_app"},
	)
	return append(profiles,
		v1.MobileProfile{
			Target:          v1.MobileTargetInteractive,
			InputPolicy:     v1.MobilePolicyTargeted,
			PrivilegeTier:   v1.MobilePrivilegeAppSandbox,
			AllowedPackages: slices.Clone(allowedPackages),
			Observations:    slices.Clone(observations),
			Actions: []v1.MobileActionSpec{
				{Kind: "invoke", Mode: "accessibility"},
				{Kind: "set_value", Mode: "accessibility"},
			},
		},
		v1.MobileProfile{
			Target:          v1.MobileTargetInteractive,
			InputPolicy:     v1.MobilePolicyShared,
			PrivilegeTier:   v1.MobilePrivilegeAppSandbox,
			AllowedPackages: slices.Clone(allowedPackages),
			Observations:    slices.Clone(observations),
			Actions:         sharedActions,
		},
	)
}

func (b *Backend) StartStrictSession(ctx context.Context, opts machine.StrictMobileOptions, device android.DeviceInfo, target android.DeviceTarget) (*machine.StrictMobileSession, v1.MobileSession, error) {
	if opts.Request.Require.PrivilegeTier != v1.MobilePrivilegeAppSandbox || opts.Request.Require.Target != v1.MobileTargetInteractive {
		return nil, v1.MobileSession{}, v1.ErrCapabilityUnavailable
	}
	id := b.cfg.Identity
	if device.ID != id.MachineID || target != b.expectedTarget() {
		return nil, v1.MobileSession{}, errors.New("android target does not match on-device identity")
	}
	conn, err := b.dial(ctx, b.cfg.SocketNetwork, b.cfg.SocketAddress)
	if err != nil {
		return nil, v1.MobileSession{}, err
	}
	return android.StartConnectedSession(ctx, android.ConnectedSessionOptions{
		Mobile:        opts,
		Device:        device,
		Conn:          conn,
		AuthToken:     b.cfg.AuthToken,
		ExpectedUID:   id.UID,
		WorkerVersion: id.WorkerVersion,
		WorkerSHA256:  id.WorkerSHA256,
		DisplayID:     "0",
	})
}

func (b *Backend) Close() error {
	return nil
}
