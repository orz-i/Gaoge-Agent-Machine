package integration

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

func testRemoteDesktopTarget() remoteDesktopTarget {
	return remoteDesktopTarget{
		MachineID: strings.Repeat("a", 64), Workspace: "gam-workspace-" + strings.Repeat("b", 32),
		ImageID: "sha256:" + strings.Repeat("c", 64), AppID: tkEditor,
	}
}

func TestRemoteDesktopConfigRequiresPinnedTarget(t *testing.T) {
	// Decode only. The external entry must reject these before connecting.
	cfg := remoteDesktopConfig{
		BaseURL: "https://192.168.20.7:8787", Target: testRemoteDesktopTarget(),
		TokenFile: "token", ServerCAFile: "ca", CertificateFile: "cert", PrivateKeyFile: "key",
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var got remoteDesktopConfig
	if err := v1.DecodeDesktopJSON(data, &got); err != nil || got != cfg {
		t.Fatalf("cannot decode a pinned target: %v", err)
	}
	for _, change := range [][2]string{
		{cfg.BaseURL, "http://192.168.20.7:8787"},
		{cfg.BaseURL, "https://127.0.0.1:8787"},
		{cfg.BaseURL, "https://203.0.113.7:8787"},
		{cfg.BaseURL, "https://example.invalid:8787"},
		{cfg.BaseURL, cfg.BaseURL + "/v1"},
		{cfg.BaseURL, "https://192.168.20.7:0"},
		{cfg.Target.MachineID, "local"},
		{cfg.Target.MachineID, cfg.Target.MachineID[:12]},
		{cfg.Target.Workspace, "local"},
		{cfg.Target.ImageID, "gam:latest"},
		{tkEditor, "unknown"},
		{`"machine_id":`, `"machine_id":"local","machine_id":`},
		{`"target":`, `"allow_local":true,"target":`},
	} {
		bad := bytes.Replace(data, []byte(change[0]), []byte(change[1]), 1)
		if v1.DecodeDesktopJSON(bad, &got) == nil {
			t.Errorf("accepted unpinned configuration for %q", change[1])
		}
	}
}

// The fake advertises a usable legacy desktop throughout. Any POST, guest
// operation, fallback to local or attempt to remove another session fails.
func TestRemoteDesktopRefusalPrecedesWrites(t *testing.T) {
	for _, fault := range []string{"machine", "workspace", "image", "backend", "os", "stopped", "busy", "split_offer", "revoked"} {
		t.Run(fault, func(t *testing.T) {
			target := testRemoteDesktopTarget()
			m := v1.Machine{ID: target.MachineID, Backend: "container", Workspace: target.Workspace, Image: target.ImageID, OS: "linux", State: v1.Running, Desktop: true, Terminal: true}
			p := desktopRequest(target.AppID).Require
			d := v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}, Capabilities: []v1.DesktopProfile{p}}
			switch fault {
			case "machine":
				m.ID = "local"
			case "workspace":
				m.Workspace = "gam-workspace-" + strings.Repeat("d", 32)
			case "image":
				m.Image = "sha256:" + strings.Repeat("e", 64)
			case "backend":
				m.Backend = "local"
			case "os":
				m.OS = ""
			case "stopped":
				m.State = v1.Stopped
			case "busy":
				d.Desktops = []v1.DesktopSession{{ComputerSession: v1.ComputerSession{ID: "other", MachineID: target.MachineID, Kind: "desktop"}}}
			case "split_offer":
				d.Capabilities = append(d.Capabilities, p)
				d.Capabilities[0].Actions, d.Capabilities[1].Actions = p.Actions[:1], p.Actions[1:]
			}
			var discovered atomic.Int32
			path := v1.Prefix + "/machines/" + target.MachineID
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				var reply any
				switch r.Method + " " + r.URL.RequestURI() {
				case "GET " + path:
					reply = m
				case "GET " + path + "/desktops?include=capabilities":
					reply = d
					if discovered.Add(1) > 1 && fault == "revoked" {
						reply = v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}, Capabilities: []v1.DesktopProfile{}}
					}
				default:
					t.Errorf("unexpected request to unapproved target: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusForbidden)
					return
				}
				if err := json.NewEncoder(w).Encode(reply); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			c, err := client.New(server.URL, "test-only")
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if h, _, err := target.open(t.Context(), c); h != nil || err == nil {
				t.Fatal("accepted an unapproved target")
			}
			want := map[string]int32{"busy": 1, "split_offer": 1, "revoked": 2}[fault]
			if found := discovered.Load(); found != want {
				t.Fatalf("expected %d discovery requests, got %d", want, found)
			}
		})
	}
}
