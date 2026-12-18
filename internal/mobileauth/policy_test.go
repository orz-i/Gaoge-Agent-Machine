package mobileauth

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func mobileOperator(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return public, private
}

func mobileTarget(transport string) Target {
	return Target{
		MachineID:        "android-" + strings.Repeat("a", 64),
		BuildFingerprint: "google/sdk_gphone64_x86_64/emu64:35/AB1A.240505.005/12000000:userdebug/test-keys",
		WorkerVersion:    "android-agent-1",
		WorkerSHA256:     "sha256:" + strings.Repeat("b", 64),
		Transport:        transport,
	}
}

func mobileGrantProfile(tier string) v1.MobileProfile {
	return v1.MobileProfile{
		Target:          v1.MobileTargetManaged,
		InputPolicy:     v1.MobilePolicyIsolated,
		PrivilegeTier:   tier,
		AllowedPackages: []string{"com.example.app", "com.example.other"},
		Observations:    []string{v1.MobileObservationScreenshot},
		Actions: []v1.MobileActionSpec{
			{Kind: "tap", CoordSpace: "frame"},
			{Kind: "type", TextChannel: v1.MobileTextChannelAccessibility},
			{Kind: "key", Key: "enter"},
		},
	}
}

func mobileGrantDocument(t *testing.T, public ed25519.PublicKey, grants ...mobileGrant) document {
	t.Helper()
	encoded := base64.StdEncoding.EncodeToString(public)
	return document{Version: 1, OperatorPublicKey: &encoded, Devices: grants}
}

func makeMobileGrant(target Target, profile v1.MobileProfile) mobileGrant {
	grant := mobileGrant{Target: target, ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano), Accepted: profile}
	if profile.Target == v1.MobileTargetManaged && profile.InputPolicy == v1.MobilePolicyIsolated {
		grant.Exclusive = true
	}
	return grant
}

func writeMobilePolicy(t *testing.T, path string, doc document) {
	t.Helper()
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.WritePrivateFile(path, body); err != nil {
		t.Fatal(err)
	}
}

func TestMobilePolicyOmissionDeniesAll(t *testing.T) {
	t.Parallel()
	source, err := Open("", "")
	if err != nil || source.Configured() {
		t.Fatalf("unconfigured source: %v", err)
	}
	policy, err := source.Read(RuntimeFlags{AllowRoot: true, AllowInsecureTCP: true})
	if err != nil || policy.MayDiscover("android-"+strings.Repeat("a", 64)) {
		t.Fatalf("omitted policy allowed discovery: %v", err)
	}
}

func TestMobilePolicyRuntimeGates(t *testing.T) {
	t.Parallel()
	public, _ := mobileOperator(t)
	rootTarget := mobileTarget("usb")
	tcpTarget := mobileTarget("tcp")
	tcpTarget.MachineID = "android-" + strings.Repeat("c", 64)
	tcpProfile := mobileGrantProfile(v1.MobilePrivilegeAppSandbox)
	tcpGrant := makeMobileGrant(tcpTarget, tcpProfile)
	tcpGrant.AllowInsecureTCP = false
	doc := mobileGrantDocument(t, public, makeMobileGrant(rootTarget, mobileGrantProfile(v1.MobilePrivilegeRoot)), tcpGrant)
	policy, err := decodePolicy(mustMarshalMobileDocument(t, doc), RuntimeFlags{})
	if err != nil {
		t.Fatal(err)
	}
	if policy.MayDiscover(rootTarget.MachineID) || policy.MayDiscover(tcpTarget.MachineID) {
		t.Fatal("runtime flags did not deny privileged or insecure grants")
	}
	if policy.AllowsRootDiscovery(rootTarget.MachineID) {
		t.Fatal("root discovery ignored its runtime flag")
	}
	policy, err = decodePolicy(mustMarshalMobileDocument(t, doc), RuntimeFlags{AllowRoot: true, AllowInsecureTCP: true})
	if err != nil {
		t.Fatal(err)
	}
	if !policy.MayDiscover(rootTarget.MachineID) || policy.MayDiscover(tcpTarget.MachineID) {
		t.Fatal("TCP grant ignored its policy flag")
	}
	if !policy.AllowsRootDiscovery(rootTarget.MachineID) {
		t.Fatal("root discovery remained unavailable")
	}
	tcpGrant.AllowInsecureTCP = true
	doc = mobileGrantDocument(t, public, makeMobileGrant(rootTarget, mobileGrantProfile(v1.MobilePrivilegeRoot)), tcpGrant)
	policy, err = decodePolicy(mustMarshalMobileDocument(t, doc), RuntimeFlags{AllowRoot: true, AllowInsecureTCP: true})
	if err != nil || !policy.MayDiscover(tcpTarget.MachineID) {
		t.Fatalf("permitted TCP grant denied: %v", err)
	}
}

func TestMobilePolicyAcceptsOnDeviceAppSandbox(t *testing.T) {
	t.Parallel()
	public, _ := mobileOperator(t)
	target := mobileTarget(v1.MobileTransportOnDevice)
	profile := mobileGrantProfile(v1.MobilePrivilegeAppSandbox)
	policy, err := decodePolicy(mustMarshalMobileDocument(t, mobileGrantDocument(t, public, makeMobileGrant(target, profile))), RuntimeFlags{})
	if err != nil {
		t.Fatal(err)
	}
	if !policy.MayDiscover(target.MachineID) {
		t.Fatal("on-device app_sandbox grant was denied")
	}
}

func managedSharedProfile(tier string) v1.MobileProfile {
	profile := mobileGrantProfile(tier)
	profile.InputPolicy = v1.MobilePolicyShared
	return profile
}

func sandboxTarget(target Target, guestSHA256 string) SandboxTarget {
	return SandboxTarget{
		MachineID:        target.MachineID,
		BuildFingerprint: target.BuildFingerprint,
		Transport:        target.Transport,
		GuestSHA256:      guestSHA256,
	}
}

func TestMobileVirtualDisplayAndExclusiveGates(t *testing.T) {
	t.Parallel()
	public, _ := mobileOperator(t)
	sharedTarget := mobileTarget("usb")
	sharedGrant := makeMobileGrant(sharedTarget, managedSharedProfile(v1.MobilePrivilegeAppSandbox))
	sharedGrant.AllowVirtualDisplay = true
	policy, err := decodePolicy(mustMarshalMobileDocument(t, mobileGrantDocument(t, public, sharedGrant)), RuntimeFlags{})
	if err != nil {
		t.Fatal(err)
	}
	if policy.MayDiscover(sharedTarget.MachineID) || policy.AllowsVirtualDisplay(sharedTarget.MachineID) {
		t.Fatal("virtual display runtime flag did not deny a shared grant")
	}
	isolatedTarget := mobileTarget("usb")
	isolatedTarget.MachineID = "android-" + strings.Repeat("c", 64)
	isolatedGrant := makeMobileGrant(isolatedTarget, mobileGrantProfile(v1.MobilePrivilegeAppSandbox))
	doc := mobileGrantDocument(t, public, sharedGrant, isolatedGrant)
	flags := RuntimeFlags{AllowVirtualDisplay: true}
	policy, err = decodePolicy(mustMarshalMobileDocument(t, doc), flags)
	if err != nil {
		t.Fatal(err)
	}
	if !policy.MayDiscover(sharedTarget.MachineID) || !policy.AllowsVirtualDisplay(sharedTarget.MachineID) {
		t.Fatal("permitted virtual display grant was denied")
	}
	if policy.AllowsVirtualDisplay(isolatedTarget.MachineID) || !policy.AllowsExclusive(isolatedTarget.MachineID) {
		t.Fatal("exclusive managed grant was not evaluated independently")
	}
	isolatedGrant.Exclusive = false
	doc = mobileGrantDocument(t, public, sharedGrant, isolatedGrant)
	policy, err = decodePolicy(mustMarshalMobileDocument(t, doc), flags)
	if err != nil {
		t.Fatal(err)
	}
	if policy.MayDiscover(isolatedTarget.MachineID) || policy.AllowsExclusive(isolatedTarget.MachineID) {
		t.Fatal("non-exclusive managed grant was permitted")
	}
	sharedGrant.AllowVirtualDisplay = false
	policy, err = decodePolicy(mustMarshalMobileDocument(t, mobileGrantDocument(t, public, sharedGrant)), flags)
	if err != nil {
		t.Fatal(err)
	}
	if policy.MayDiscover(sharedTarget.MachineID) || policy.AllowsVirtualDisplay(sharedTarget.MachineID) {
		t.Fatal("virtual display grant ignored its grant flag")
	}
}

func TestMobileSandboxForAndTargetValidation(t *testing.T) {
	t.Parallel()
	public, _ := mobileOperator(t)
	target := mobileTarget("usb")
	guestSHA256 := "sha256:" + strings.Repeat("c", 64)
	filesGrant := makeMobileGrant(target, mobileGrantProfile(v1.MobilePrivilegeAppSandbox))
	filesGrant.AllowFiles = true
	filesGrant.GuestSHA256 = guestSHA256
	operationsGrant := makeMobileGrant(target, mobileGrantProfile(v1.MobilePrivilegeADBShell))
	operationsGrant.AllowOperations = true
	operationsGrant.GuestSHA256 = guestSHA256
	policy, err := decodePolicy(mustMarshalMobileDocument(t, mobileGrantDocument(t, public, filesGrant, operationsGrant)), RuntimeFlags{AllowSandbox: true})
	if err != nil {
		t.Fatal(err)
	}
	sandbox := sandboxTarget(target, guestSHA256)
	if err := sandbox.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := policy.SandboxFor(sandbox); got != (SandboxAccess{Files: true, Operations: true}) {
		t.Fatalf("sandbox access = %+v", got)
	}
	for _, bad := range []SandboxTarget{
		{MachineID: target.MachineID, BuildFingerprint: target.BuildFingerprint, Transport: target.Transport},
		{MachineID: target.MachineID, BuildFingerprint: target.BuildFingerprint, Transport: target.Transport, GuestSHA256: "sha256:bad"},
	} {
		if got := policy.SandboxFor(bad); got != (SandboxAccess{}) {
			t.Errorf("invalid sandbox target %+v received %+v", bad, got)
		}
	}
	operationsGrant.AllowTerminal = true
	operationsGrant.GuestSHA256 = ""
	if _, err := decodePolicy(mustMarshalMobileDocument(t, mobileGrantDocument(t, public, operationsGrant)), RuntimeFlags{AllowSandbox: true}); err == nil {
		t.Fatal("accepted sandbox grant without guestSha256")
	}
}

func TestMobileAuthorizeSandboxRechecksCurrentPolicy(t *testing.T) {
	t.Parallel()
	public, _ := mobileOperator(t)
	target := mobileTarget("usb")
	guestSHA256 := "sha256:" + strings.Repeat("d", 64)
	grant := makeMobileGrant(target, mobileGrantProfile(v1.MobilePrivilegeAppSandbox))
	grant.AllowFiles = true
	grant.GuestSHA256 = guestSHA256
	doc := mobileGrantDocument(t, public, grant)
	path := filepath.Join(t.TempDir(), "private", "mobile-policy.json")
	writeMobilePolicy(t, path, doc)
	source, err := Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	policy, err := source.Read(RuntimeFlags{AllowSandbox: true})
	if err != nil {
		t.Fatal(err)
	}
	sandbox := sandboxTarget(target, guestSHA256)
	if err := policy.AuthorizeSandbox(sandbox, "files"); err != nil {
		t.Fatal(err)
	}
	grant.AllowFiles = false
	doc = mobileGrantDocument(t, public, grant)
	writeMobilePolicy(t, path, doc)
	if err := policy.AuthorizeSandbox(sandbox, "files"); err == nil {
		t.Fatal("revoked sandbox grant remained authorized")
	}
	grant.AllowFiles = true
	grant.GuestSHA256 = ""
	doc = mobileGrantDocument(t, public, grant)
	writeMobilePolicy(t, path, doc)
	if err := policy.AuthorizeSandbox(sandbox, "files"); err == nil {
		t.Fatal("sandbox authorization ignored missing guestSha256")
	}
}

func TestMobileSettingsNamespaceGrantIsExact(t *testing.T) {
	t.Parallel()
	public, _ := mobileOperator(t)
	target := mobileTarget("usb")
	profile := mobileGrantProfile(v1.MobilePrivilegeRoot)
	profile.Actions = []v1.MobileActionSpec{{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceSystem}}
	grant := makeMobileGrant(target, profile)
	policy, err := decodePolicy(mustMarshalMobileDocument(t, mobileGrantDocument(t, public, grant)), RuntimeFlags{AllowRoot: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.Allows(target, profile, time.Now()); err != nil {
		t.Fatal(err)
	}
	require := profile
	require.Actions = []v1.MobileActionSpec{{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceSecure}}
	if err := policy.Allows(target, require, time.Now()); err == nil {
		t.Fatal("settings namespace was not pinned in mobile policy")
	}
}

func mustMarshalMobileDocument(t *testing.T, doc document) []byte {
	t.Helper()
	body, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestMobileFilterIntersectsOneOfferWithoutMutation(t *testing.T) {
	t.Parallel()
	public, _ := mobileOperator(t)
	target := mobileTarget("usb")
	grant := makeMobileGrant(target, mobileGrantProfile(v1.MobilePrivilegeAppSandbox))
	policy, err := decodePolicy(mustMarshalMobileDocument(t, mobileGrantDocument(t, public, grant)), RuntimeFlags{})
	if err != nil {
		t.Fatal(err)
	}
	offer := grant.Accepted
	offer.Observations = []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows}
	offer.Actions = append(offer.Actions, v1.MobileActionSpec{Kind: "key", Key: "escape"})
	offer.AllowedPackages = []string{"com.example.app", "com.example.third"}
	got := policy.Filter(target, []v1.MobileProfile{offer}, time.Now())
	if len(got) != 1 || !got[0].Covers(got[0]) || len(got[0].Actions) != 3 || len(got[0].Observations) != 1 || len(got[0].AllowedPackages) != 1 || got[0].AllowedPackages[0] != "com.example.app" {
		t.Fatalf("unexpected filtered profile: %+v", got)
	}
	if len(offer.Actions) != 4 || len(offer.Observations) != 2 || len(offer.AllowedPackages) != 2 {
		t.Fatal("filter mutated the offer")
	}
}

func TestMobileAllowsReauthorizeAndAuthorizeControl(t *testing.T) {
	t.Parallel()
	public, private := mobileOperator(t)
	target := mobileTarget("usb")
	profile := mobileGrantProfile(v1.MobilePrivilegeAppSandbox)
	doc := mobileGrantDocument(t, public, makeMobileGrant(target, profile))
	path := filepath.Join(t.TempDir(), "private", "mobile-policy.json")
	writeMobilePolicy(t, path, doc)
	source, err := Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	policy, err := source.Read(RuntimeFlags{})
	if err != nil {
		t.Fatal(err)
	}
	require := profile
	require.Actions = require.Actions[:1]
	require.AllowedPackages = require.AllowedPackages[:1]
	if err := policy.Allows(target, require, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := policy.Allows(target, func() v1.MobileProfile { p := require; p.PrivilegeTier = v1.MobilePrivilegeADBShell; return p }(), time.Now()); err == nil {
		t.Fatal("privilege tier changed during admission")
	}
	signature, err := SignControl(private, target.MachineID, "session-1", "manual", 1)
	if err != nil {
		t.Fatal(err)
	}
	request := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	if err := policy.AuthorizeControl(target, profile, "session-1", request, []string{signature}); err != nil {
		t.Fatal(err)
	}
	doc.Devices[0].Accepted.Actions = doc.Devices[0].Accepted.Actions[:1]
	writeMobilePolicy(t, path, doc)
	if err := policy.Reauthorize(target, profile); err == nil {
		t.Fatal("narrowed replacement policy remained authorized")
	}
}

func TestMobilePolicyRejectsMalformedDocuments(t *testing.T) {
	t.Parallel()
	public, _ := mobileOperator(t)
	good := mobileGrantDocument(t, public, makeMobileGrant(mobileTarget("usb"), mobileGrantProfile(v1.MobilePrivilegeAppSandbox)))
	for _, mutate := range []func(*document){
		func(d *document) { d.Version = 2 },
		func(d *document) { d.Devices[0].MachineID = "android-bad" },
		func(d *document) { d.Devices[0].WorkerSHA256 = "sha256:bad" },
		func(d *document) { d.Devices[0].Accepted.PrivilegeTier = "operator" },
		func(d *document) { d.Devices[0].Accepted.AllowedPackages = nil },
		func(d *document) {
			d.Devices[0].Accepted.AllowedPackages = nil
			d.Devices[0].Accepted.Actions = []v1.MobileActionSpec{{Kind: "launch_app"}}
		},
	} {
		bad := good
		bad.Devices = append([]mobileGrant(nil), good.Devices...)
		bad.Devices[0].Accepted = good.Devices[0].Accepted
		mutate(&bad)
		if _, err := decodePolicy(mustMarshalMobileDocument(t, bad), RuntimeFlags{}); err == nil {
			t.Fatal("accepted malformed mobile policy")
		}
	}
	if _, err := decodePolicy([]byte(`{"version":1,"devices":[]}`), RuntimeFlags{}); err != nil {
		// Read-only empty policy is a valid deny-all document.
		t.Fatal(err)
	}
	if _, err := decodePolicy([]byte(`{"version":1,"devices":null}`), RuntimeFlags{}); err == nil {
		t.Fatal("accepted null devices")
	}
	if err := (Policy{}).Allows(mobileTarget("usb"), mobileGrantProfile(v1.MobilePrivilegeAppSandbox), time.Now()); err == nil {
		t.Fatal("zero policy allowed access")
	}
}
