package desktopauth

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func mustDecode(t *testing.T, body string, allowHost bool) Policy {
	t.Helper()
	p, err := decodePolicy([]byte(body), allowHost)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func hostProfile(policy string) v1.DesktopProfile {
	p := v1.DesktopProfile{Target: "interactive", InputPolicy: policy, Observations: []string{"screenshot"}, Actions: []v1.DesktopActionSpec{}}
	switch policy {
	case "shared":
		p.Actions = []v1.DesktopActionSpec{{Kind: "type"}}
	case "targeted":
		p.Observations = []string{"windows", "tree"}
		p.Actions = []v1.DesktopActionSpec{{Kind: "invoke", Mode: "accessibility"}}
	}
	return p
}

func TestLegacyAndNegotiatedGrantsAreIndependent(t *testing.T) {
	compat, err := Open("", "")
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 64)
	other := strings.Repeat("b", 64)
	local := Target{MachineID: "local"}
	read := hostProfile("read_only")
	for _, host := range []bool{false, true} {
		p, err := compat.Read(host)
		if err != nil || p.AllowsLegacy("local") != host || !p.AllowsLegacy(id) || p.AllowsLegacy("bad") || p.MayDiscover("local") || p.MayDiscover(id) || p.Allows(local, read) {
			t.Fatalf("default access changed (host=%v): %v", host, err)
		}
		p = mustDecode(t, `{"version":1,"legacyMachines":["local","`+id+`"]}`, host)
		if p.AllowsLegacy("local") != host || !p.AllowsLegacy(id) || p.AllowsLegacy(other) || p.MayDiscover("local") || p.Allows(local, read) {
			t.Fatalf("legacy grant leaked (host=%v)", host)
		}
		p = mustDecode(t, `{"version":1,"interactive":["read_only"]}`, host)
		if p.AllowsLegacy("local") || p.AllowsLegacy(id) || p.MayDiscover("local") != host || p.Allows(local, read) != host || p.Allows(Target{MachineID: id}, read) {
			t.Fatalf("read-only grant leaked (host=%v)", host)
		}
		profiles := p.Filter(local, []v1.DesktopProfile{hostProfile("targeted"), read, hostProfile("shared")})
		if profiles == nil || host && (len(profiles) != 1 || !profiles[0].Covers(read)) || !host && len(profiles) != 0 {
			t.Fatalf("read-only filter (host=%v): %+v", host, profiles)
		}
	}
}

func TestInteractiveGrantsNeverImplyOtherUses(t *testing.T) {
	pub, _ := operator(t)
	policies := []string{"shared", "targeted", "read_only"}
	for _, name := range policies {
		body := `{"version":1,"operatorPublicKey":"` + base64.StdEncoding.EncodeToString(pub) + `","interactive":["` + name + `"]}`
		for _, host := range []bool{true, false} {
			p := mustDecode(t, body, host)
			for _, candidate := range policies {
				if p.Allows(Target{MachineID: "local"}, hostProfile(candidate)) != (host && name == candidate) || p.AllowsLegacy("local") {
					t.Fatalf("unexpected %s access via %s (host=%v)", candidate, name, host)
				}
			}
		}
	}
}

// Synthetic policy only. Driver support and physical isolation are separate.
func managedDocument(t *testing.T) document {
	t.Helper()
	pub, _ := operator(t)
	key := base64.StdEncoding.EncodeToString(pub)
	return document{Version: 1, OperatorPublicKey: &key, Managed: []managedGrant{{
		Target: Target{MachineID: strings.Repeat("a", 64), Runtime: "docker", ImageID: "sha256:" + strings.Repeat("b", 64), WorkerVersion: "test-v1"},
		Accepted: v1.DesktopProfile{
			Target: "managed", InputPolicy: "isolated", AppID: "test.editor", Observations: []string{"screenshot"},
			Actions: []v1.DesktopActionSpec{{Kind: "type"}, {Kind: "key", Key: "enter"}},
		},
		ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}}}
}

func marshal(t *testing.T, doc document) string {
	t.Helper()
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestManagedGrantRequiresExactTargetAndAcceptedCombination(t *testing.T) {
	for _, runtime := range []string{"docker", "wslc"} {
		doc := managedDocument(t)
		doc.Managed[0].Runtime = runtime
		g := doc.Managed[0]
		p := mustDecode(t, marshal(t, doc), false)
		if !p.MayDiscover(g.MachineID) || !p.Allows(g.Target, g.Accepted) || p.MayDiscover("local") || p.AllowsLegacy(g.MachineID) {
			t.Fatalf("incorrect managed access for %s", runtime)
		}
		for _, mutate := range []func(*Target, *v1.DesktopProfile){
			func(v *Target, _ *v1.DesktopProfile) { v.MachineID = "local" },
			func(v *Target, _ *v1.DesktopProfile) { v.MachineID = strings.Repeat("c", 64) },
			func(v *Target, _ *v1.DesktopProfile) {
				v.Runtime = map[string]string{"docker": "wslc", "wslc": "docker"}[runtime]
			},
			func(v *Target, _ *v1.DesktopProfile) { v.ImageID = "latest" },
			func(v *Target, _ *v1.DesktopProfile) { v.ImageID = "sha256:" + strings.Repeat("c", 64) },
			func(v *Target, _ *v1.DesktopProfile) { v.WorkerVersion = "test-v2" },
			func(_ *Target, v *v1.DesktopProfile) { v.AppID = "test.Editor" },
			func(_ *Target, v *v1.DesktopProfile) { v.InputPolicy = "shared" },
			func(_ *Target, v *v1.DesktopProfile) { v.Observations = []string{"screenshot", "windows"} },
			func(_ *Target, v *v1.DesktopProfile) { v.Actions = []v1.DesktopActionSpec{{Kind: "key", Key: "tab"}} },
		} {
			target, profile := g.Target, g.Accepted
			mutate(&target, &profile)
			if p.Allows(target, profile) {
				t.Errorf("accepted mismatched evidence %+v for %+v", target, profile)
			}
		}
	}
}

func TestManagedFilterDoesNotMergeCandidatesOrMutateGrants(t *testing.T) {
	doc := managedDocument(t)
	g := doc.Managed[0]
	p := mustDecode(t, marshal(t, doc), false)
	one, two, none, unknown := g.Accepted, g.Accepted, g.Accepted, g.Accepted
	one.Observations = []string{"windows", "screenshot"}
	one.Actions = []v1.DesktopActionSpec{{Kind: "key", Key: "escape"}, {Kind: "type"}}
	two.Actions = g.Accepted.Actions[1:]
	none.Actions = one.Actions[:1]
	unknown.AppID = "unknown.app"
	got := p.Filter(g.Target, []v1.DesktopProfile{one, two, none, unknown})
	if len(got) != 2 || !slices.Equal(got[0].Actions, one.Actions[1:]) || !slices.Equal(got[0].Observations, g.Accepted.Observations) || !got[1].Covers(two) {
		t.Fatalf("incorrect grant intersection: %+v", got)
	}
	for _, offer := range got {
		if offer.Covers(g.Accepted) {
			t.Fatal("merged driver offers")
		}
	}
	got[0].Actions[0].Kind = "unknown"
	if one.Actions[1].Kind != "type" || !p.Allows(g.Target, g.Accepted) {
		t.Fatal("caller can modify policy through returned profile")
	}
}

func TestExpiryRevokesManagedAccessEvenOnSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		doc := managedDocument(t)
		g := doc.Managed[0]
		p := mustDecode(t, marshal(t, doc), true)
		if !p.Allows(g.Target, g.Accepted) {
			t.Fatal("unexpired grant denied")
		}
		time.Sleep(time.Hour) // Advance the synthetic clock exactly to expiresAt.
		if p.MayDiscover(g.MachineID) || p.Allows(g.Target, g.Accepted) || p.AllowsLegacy(g.MachineID) || len(p.Filter(g.Target, []v1.DesktopProfile{g.Accepted})) != 0 {
			t.Fatal("expired grant remained active")
		}
	})
}

func TestRejectMalformedPolicy(t *testing.T) {
	for _, body := range []string{
		``, `null`, `{}`, `{"version":2}`, `{"version":1} {}`, `{"Version":1}`, `{"version":1,"version":1}`,
		`{"version":1,"\u0076ersion":1}`, `{"version":1,"shared":true}`, `{"version":1,"interactive":null}`,
		`{"version":1,"interactive":["read_only","read_only"]}`, `{"version":1,"interactive":["isolated"]}`,
		`{"version":1,"legacyMachines":["*"]}`, `{"version":1,"legacyMachines":["local","local"]}`,
		`{"version":1,"operatorPublicKey":""}`, `{"version":1,"operatorPublicKey":null}`, `{"version":1,"operatorPublicKey":"not-a-key"}`,
		`{"version":1,"operatorPublicKey":"` + base64.StdEncoding.EncodeToString(make([]byte, 32)) + `"}`,
		`{"version":1,"interactive":["targeted"]}`, `{"version":1,"interactive":["shared"]}`,
	} {
		if _, err := decodePolicy([]byte(body), true); err == nil {
			t.Errorf("accepted malformed policy %s", body)
		}
	}
}

func TestRejectInvalidManagedRecords(t *testing.T) {
	doc := managedDocument(t)
	good := marshal(t, doc)
	for _, replacement := range [][2]string{
		{`"runtime":`, `"unknown":`},
		{`"runtime":`, `"runtime":"wslc","runtime":`},
		{`"docker"`, `"other"`},
		{doc.Managed[0].MachineID, "local"},
		{doc.Managed[0].MachineID, "*"},
		{doc.Managed[0].ImageID, "gam:latest"},
		{doc.Managed[0].ImageID, "sha256:abc123"},
		{`"test-v1"`, `""`},
		{`"test-v1"`, `"*"`},
		{`"test.editor"`, `"*"`},
		{`"test.editor"`, `"../some/path"`},
		{`"test.editor"`, `"test.editor","appId":"test.editor"`},
		{`"enter"`, `"ctrl+x"`},
		{`"isolated"`, `"shared"`},
		{`"screenshot"`, `"windows"`},
		{`"kind":"type"`, `"kind":"type","key":""`},
		{doc.Managed[0].ExpiresAt, "never"},
		{doc.Managed[0].ExpiresAt, "2030-01-01T01:01:01+24:60"},
		{doc.Managed[0].ExpiresAt, "2030-02-30T01:01:01Z"},
	} {
		bad := strings.Replace(good, replacement[0], replacement[1], 1)
		if _, err := decodePolicy([]byte(bad), true); err == nil {
			t.Errorf("accepted malformed managed record: %s", bad)
		}
	}
	doc.Managed = append(doc.Managed, doc.Managed[0])
	doc.Managed[1].Accepted.Actions = doc.Managed[0].Accepted.Actions[:1]
	if _, err := decodePolicy([]byte(marshal(t, doc)), true); err == nil {
		t.Fatal("duplicate grant with conflicting scope accepted")
	}
}
