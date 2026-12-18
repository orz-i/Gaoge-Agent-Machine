package v1_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func mobileManagedProfile() v1.MobileProfile {
	return v1.MobileProfile{
		Target:          v1.MobileTargetManaged,
		InputPolicy:     v1.MobilePolicyIsolated,
		PrivilegeTier:   v1.MobilePrivilegeAppSandbox,
		AllowedPackages: []string{"com.example.app", "com.example.other"},
		Observations:    []string{v1.MobileObservationScreenshot},
		Actions: []v1.MobileActionSpec{
			{Kind: "tap", CoordSpace: "frame"},
			{Kind: "type", TextChannel: v1.MobileTextChannelAccessibility},
			{Kind: "key", Key: "enter"},
		},
	}
}

func mobileInteractiveReadOnly() v1.MobileProfile {
	return v1.MobileProfile{
		Target:        v1.MobileTargetInteractive,
		InputPolicy:   v1.MobilePolicyReadOnly,
		PrivilegeTier: v1.MobilePrivilegeAppSandbox,
		Observations:  []string{v1.MobileObservationWindows, v1.MobileObservationTree},
		Actions:       []v1.MobileActionSpec{},
	}
}

func mobileSession(profile v1.MobileProfile) v1.MobileSession {
	session := v1.MobileSession{
		ComputerSession: v1.ComputerSession{
			ID:        "mobile-session",
			MachineID: "android-" + strings.Repeat("a", 64),
			Kind:      "mobile",
			ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
		},
		Bound:     &profile,
		DisplayID: "display-1",
		Width:     1080,
		Height:    2400,
		Rotation:  0,
		Displays:  []v1.MobileDisplay{{ID: "display-1", Primary: true, Width: 1080, Height: 2400, Rotation: 0, DPI: 420, ScaleFactor: 3}},
	}
	if profile.InputPolicy == v1.MobilePolicyReadOnly {
		session.Control = v1.DesktopControl{Mode: v1.MobilePolicyReadOnly}
	} else {
		session.Control = v1.DesktopControl{Mode: "agent", Token: "lease-1"}
		session.ControlOwner = "agent"
		session.ControlEpoch = 1
		session.ObservationNeeded = true
	}
	if profile.Target == v1.MobileTargetManaged && profile.InputPolicy == v1.MobilePolicyShared {
		session.SharedChannels = []string{
			v1.MobileSharedChannelAudio,
			v1.MobileSharedChannelClipboard,
			v1.MobileSharedChannelNotifications,
		}
	}
	return session
}

func TestMobileProfilesRequireExactPrivilegeAndPackageScope(t *testing.T) {
	t.Parallel()
	profile := mobileManagedProfile()
	if err := profile.Validate(); err != nil || !profile.Covers(profile) {
		t.Fatalf("valid managed profile: %v", err)
	}
	for _, size := range [][2]int{{240, 240}, {1080, 2400}, {4096, 4096}} {
		request := v1.MobileStrictCreate{Width: size[0], Height: size[1], Require: profile}
		if err := request.Validate(); err != nil {
			t.Errorf("managed dimensions %v: %v", size, err)
		}
	}
	for _, request := range []v1.MobileStrictCreate{
		{Width: 239, Height: 240, Require: profile},
		{Width: 240, Height: 4097, Require: profile},
		{DisplayID: "display-1", Require: profile},
	} {
		if err := request.Validate(); err == nil {
			t.Errorf("accepted invalid managed request %+v", request)
		}
	}
	interactive := mobileInteractiveReadOnly()
	if err := (v1.MobileStrictCreate{DisplayID: "display-1", Require: interactive}).Validate(); err != nil {
		t.Fatal(err)
	}
	for _, request := range []v1.MobileStrictCreate{
		{DisplayID: "", Require: interactive},
		{DisplayID: "display-1", Width: 1080, Require: interactive},
	} {
		if err := request.Validate(); err == nil {
			t.Errorf("accepted invalid interactive request %+v", request)
		}
	}

	narrow := profile
	narrow.AllowedPackages = []string{"com.example.app"}
	if !profile.Covers(narrow) {
		t.Fatal("package subset was not covered")
	}
	narrow.AllowedPackages = nil
	if profile.Covers(narrow) {
		t.Fatal("omitted package requirement widened an allowlist")
	}
	narrow = profile
	narrow.PrivilegeTier = v1.MobilePrivilegeADBShell
	if profile.Covers(narrow) {
		t.Fatal("privilege tier was silently changed")
	}
	noPackages := profile
	noPackages.AllowedPackages = nil
	noPackages.Actions = []v1.MobileActionSpec{{Kind: "launch_app"}}
	if noPackages.Covers(noPackages) {
		t.Fatal("launch_app without an allowlist was supported")
	}
}

func TestMobileOnDeviceTransportAndAppSandbox(t *testing.T) {
	t.Parallel()
	profile := mobileInteractiveReadOnly()
	if profile.PrivilegeTier != v1.MobilePrivilegeAppSandbox {
		t.Fatal("expected app_sandbox profile fixture")
	}
	device := v1.MobileDeviceInfo{Platform: "android", Transport: v1.MobileTransportOnDevice}
	if err := device.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestMobileTargetInputPolicySupport(t *testing.T) {
	t.Parallel()
	managedShared := mobileManagedProfile()
	managedShared.InputPolicy = v1.MobilePolicyShared
	interactiveShared := managedShared
	interactiveShared.Target = v1.MobileTargetInteractive
	interactiveTargeted := interactiveShared
	interactiveTargeted.InputPolicy = v1.MobilePolicyTargeted
	interactiveTargeted.Observations = []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows, v1.MobileObservationTree}
	interactiveTargeted.Actions = []v1.MobileActionSpec{{Kind: "invoke", Mode: "accessibility"}}
	managedTargeted := interactiveTargeted
	managedTargeted.Target = v1.MobileTargetManaged
	managedReadOnly := managedShared
	managedReadOnly.InputPolicy = v1.MobilePolicyReadOnly
	managedReadOnly.Actions = []v1.MobileActionSpec{}
	interactiveIsolated := interactiveShared
	interactiveIsolated.InputPolicy = v1.MobilePolicyIsolated
	for _, test := range []struct {
		name    string
		profile v1.MobileProfile
		support bool
	}{
		{name: "managed isolated", profile: mobileManagedProfile(), support: true},
		{name: "managed shared", profile: managedShared, support: true},
		{name: "managed read only", profile: managedReadOnly},
		{name: "managed targeted", profile: managedTargeted},
		{name: "interactive shared", profile: interactiveShared, support: true},
		{name: "interactive targeted", profile: interactiveTargeted, support: true},
		{name: "interactive read only", profile: mobileInteractiveReadOnly(), support: true},
		{name: "interactive isolated", profile: interactiveIsolated},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.profile.Covers(test.profile); got != test.support {
				t.Fatalf("profile supported = %v, want %v", got, test.support)
			}
		})
	}
}

func TestMobileActionsAndObservationMetadata(t *testing.T) {
	t.Parallel()
	profile := mobileManagedProfile()
	zero := 0
	one := 1
	text := ""
	settingValue := "0"
	valid := []v1.MobileStrictAction{
		{Kind: "tap", CoordSpace: "frame", X: &zero, Y: &one, ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "long_press", CoordSpace: "frame", X: &zero, Y: &one, DurationMS: new(500), ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "swipe", CoordSpace: "frame", StartX: &zero, StartY: &zero, EndX: &one, EndY: &one, DurationMS: new(100), ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "type", TextChannel: v1.MobileTextChannelAccessibility, Text: &text, ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "key", Key: "enter", ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "invoke", Mode: "accessibility", WindowID: "window-1", Ref: "element-1", ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "set_value", Mode: "accessibility", WindowID: "window-1", Ref: "element-1", Text: &text, ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "launch_app", PackageName: "com.example.app", ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceSystem, SettingKey: "screen_brightness", SettingValue: &settingValue, ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
	}
	for _, action := range valid {
		if err := action.Validate(); err != nil {
			t.Errorf("valid action %+v: %v", action, err)
		}
	}
	for _, action := range []v1.MobileStrictAction{
		{Kind: "tap", CoordSpace: "frame", X: &zero, Y: &one, DurationMS: new(1), ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "long_press", CoordSpace: "frame", X: &zero, Y: &one, DurationMS: new(50), ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "swipe", CoordSpace: "frame", StartX: &zero, StartY: &zero, EndX: &one, EndY: &one, DurationMS: new(10), ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "type", TextChannel: "bad", Text: &text, ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "key", Key: "ctrl+x", ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "set_value", Mode: "accessibility", WindowID: "window-1", Ref: "element-1", ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "launch_app", PackageName: "../bad", ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "settings_put", Namespace: "bad", SettingKey: "screen_brightness", SettingValue: &settingValue, ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceSystem, SettingKey: "bad/key", SettingValue: &settingValue, ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceSecure, SettingKey: "key", ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceGlobal, SettingKey: "key", SettingValue: new(strings.Repeat("x", 4097)), ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceGlobal, SettingKey: "key", SettingValue: new(string([]byte{0xff})), ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceGlobal, SettingKey: "key", SettingValue: new("x\x00y"), ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
		{Kind: "tap", CoordSpace: "frame", X: &zero, Y: &one, SettingKey: "unexpected", ControlToken: "lease-1", ExpectedEpoch: 1, ObservationID: "observation-1"},
	} {
		if err := action.Validate(); err == nil {
			t.Errorf("accepted invalid action %+v", action)
		}
	}
	if err := valid[0].ValidateFor(profile, 1080, 2400); err != nil {
		t.Fatal(err)
	}
	badFrame := valid[0]
	badFrame.X = new(1080)
	if err := badFrame.ValidateFor(profile, 1080, 2400); err == nil {
		t.Fatal("accepted action outside frame")
	}
	badPackage := valid[7]
	badPackage.PackageName = "com.other.app"
	if err := badPackage.ValidateFor(profile, 1080, 2400); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("unexpected package error: %v", err)
	}

	session := mobileSession(profile)
	frame := v1.MobileScreenshotResult{PNG: []byte("png"), ObservationID: "observation-1", Width: 1080, Height: 2400, Rotation: 0, DisplayID: "display-1", DPI: 420, ScaleFactor: 3}
	if err := frame.ValidateFor(session); err != nil {
		t.Fatal(err)
	}
	frame.Rotation = 90
	if !errors.Is(frame.ValidateFor(session), v1.ErrOrientationChanged) {
		t.Fatalf("rotation change was not stale: %v", frame.ValidateFor(session))
	}
}

func TestMobileSettingsNamespaceIsPinnedInProfiles(t *testing.T) {
	t.Parallel()
	system := v1.MobileActionSpec{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceSystem}
	secure := v1.MobileActionSpec{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceSecure}
	profile := mobileManagedProfile()
	profile.PrivilegeTier = v1.MobilePrivilegeRoot
	profile.Actions = []v1.MobileActionSpec{system}
	if !profile.Covers(profile) {
		t.Fatal("valid root settings_put profile was unsupported")
	}
	require := profile
	require.Actions = []v1.MobileActionSpec{secure}
	if profile.Covers(require) {
		t.Fatal("settings_put namespace was not pinned")
	}
	for _, action := range []v1.MobileActionSpec{
		{Kind: "settings_put"},
		{Kind: "settings_put", Namespace: "bad"},
		{Kind: "tap", CoordSpace: "frame", Namespace: v1.MobileSettingsNamespaceSystem},
	} {
		if err := action.Validate(); err == nil {
			t.Errorf("accepted invalid mobile action specification %+v", action)
		}
	}
}

func TestMobileSharedChannelsMatchSessionPolicy(t *testing.T) {
	t.Parallel()
	shared := mobileManagedProfile()
	shared.InputPolicy = v1.MobilePolicyShared
	request := v1.MobileStrictCreate{Width: 1080, Height: 2400, Require: shared}
	session := mobileSession(shared)
	if err := request.ValidateSession(session, session.MachineID, time.Now()); err != nil {
		t.Fatalf("managed shared session: %v", err)
	}
	session.Control.Token = ""
	discovery := v1.MobileDiscovery{
		Mobiles:      []v1.MobileSession{session},
		Capabilities: []v1.MobileProfile{shared},
	}
	if err := discovery.Validate(); err != nil {
		t.Fatalf("managed shared listing: %v", err)
	}
	for _, channels := range [][]string{
		nil,
		{v1.MobileSharedChannelAudio, v1.MobileSharedChannelAudio},
		{"camera"},
	} {
		bad := mobileSession(shared)
		bad.SharedChannels = channels
		if _, err := v1.EncodeMobileJSON(bad); err == nil {
			t.Errorf("encoded managed shared session with channels %v", channels)
		}
		if err := request.ValidateBound(bad); err == nil {
			t.Errorf("bound managed shared session with channels %v", channels)
		}
		bad.Control.Token = ""
		listing := v1.MobileDiscovery{
			Mobiles:      []v1.MobileSession{bad},
			Capabilities: []v1.MobileProfile{shared},
		}
		if err := listing.Validate(); err == nil {
			t.Errorf("listed managed shared session with channels %v", channels)
		}
	}
	isolated := mobileSession(mobileManagedProfile())
	isolated.SharedChannels = []string{v1.MobileSharedChannelAudio}
	if _, err := v1.EncodeMobileJSON(isolated); err == nil {
		t.Fatal("isolated session declared shared channels")
	}
	interactive := mobileSession(mobileInteractiveReadOnly())
	interactive.SharedChannels = []string{v1.MobileSharedChannelClipboard}
	if _, err := v1.EncodeMobileJSON(interactive); err == nil {
		t.Fatal("interactive session declared shared channels")
	}
}

func TestMobileListingRedactsTokensAndDigestUsesExactBytes(t *testing.T) {
	t.Parallel()
	profile := mobileManagedProfile()
	session := mobileSession(profile)
	body, err := v1.EncodeMobileJSON(session)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"token":"lease-1"`) {
		t.Fatal("created mobile session lost its control token")
	}
	session.Control.Token = ""
	discovery := v1.MobileDiscovery{
		Mobiles:      []v1.MobileSession{session},
		Capabilities: []v1.MobileProfile{profile},
	}
	body, err = v1.EncodeMobileJSON(discovery)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "lease-1") {
		t.Fatal("mobile listing leaked a control token")
	}
	var decoded v1.MobileDiscovery
	if err := v1.DecodeMobileJSON(body, &decoded); err != nil {
		t.Fatalf("listing decode: %v", err)
	}
	if err := decoded.Validate(); err != nil {
		t.Fatalf("listing round trip: %v", err)
	}

	for _, values := range [][]string{{v1.MobileContentDigest(body)}, nil, {v1.MobileContentDigest(body), v1.MobileContentDigest(body)}} {
		err := v1.VerifyMobileContentDigest(body, values)
		if len(values) == 1 && err != nil {
			t.Fatal(err)
		}
		if len(values) != 1 && err == nil {
			t.Fatalf("accepted digest values %v", values)
		}
	}
	if err := v1.VerifyMobileContentDigest(append(body, '\n'), []string{v1.MobileContentDigest(body)}); err == nil {
		t.Fatal("digest ignored transmitted whitespace")
	}

	readOnly := mobileSession(mobileInteractiveReadOnly())
	readOnly.Control.Token = ""
	readOnly.ControlOwner = ""
	readOnly.ControlEpoch = 0
	readOnly.ObservationNeeded = false
	if _, err := v1.EncodeMobileJSON(readOnly); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(readOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"controlOwner", "controlEpoch", "observationNeeded"} {
		if strings.Contains(string(data), `"`+field+`"`) {
			t.Errorf("read-only field %s was emitted", field)
		}
	}
	if !slices.Equal(decoded.Mobiles[0].Displays, session.Displays) {
		t.Fatal("mobile display mapping changed during round trip")
	}
}
