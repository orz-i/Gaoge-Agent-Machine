package integration

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

// These pins select a dedicated, pre-provisioned test container. Only the
// target GAM can verify the live worker, application and private display.
type remoteDesktopTarget struct {
	MachineID string `json:"machine_id"`
	Workspace string `json:"workspace"`
	ImageID   string `json:"image_id"`
	AppID     string `json:"app_id"`
}

type remoteDesktopConfig struct {
	BaseURL         string              `json:"base_url"`
	TokenFile       string              `json:"token_file"`
	ServerCAFile    string              `json:"server_ca_file"`
	CertificateFile string              `json:"certificate_file"`
	PrivateKeyFile  string              `json:"private_key_file"`
	Target          remoteDesktopTarget `json:"target"`
}

func (cfg remoteDesktopConfig) Validate() error {
	address, ok := strings.CutPrefix(cfg.BaseURL, "https://")
	ep, err := netip.ParseAddrPort(address)
	if !ok || err != nil || ep.Port() == 0 || !ep.Addr().IsPrivate() || ep.Addr().Zone() != "" || ep.Addr().Is4In6() {
		return errors.New("expected a private HTTPS IP address and port")
	}
	return cfg.Target.validate()
}

func (target remoteDesktopTarget) validate() error {
	fullID := regexp.MustCompile(`^[a-f0-9]{64}$`)
	digest, ok := strings.CutPrefix(target.ImageID, "sha256:")
	workspace := regexp.MustCompile(`^gam-workspace-[a-f0-9]{32}$`)
	if !fullID.MatchString(target.MachineID) || !ok || !fullID.MatchString(digest) || !workspace.MatchString(target.Workspace) {
		return errors.New("pin the full container, workspace and image content IDs")
	}
	if target.AppID != tkEditor && target.AppID != idleEditor {
		return errors.New("expected a supported private draft editor")
	}
	return nil
}

// TestRemoteDesktopAcceptance uses only a known, authorized deployment. The
// caller owns the Machine and workspace. No discovery or creation on local.
func TestRemoteDesktopAcceptance(t *testing.T) {
	switch os.Getenv("GAM_REMOTE_DESKTOP") {
	case "", "0":
		t.Skip("set GAM_REMOTE_DESKTOP=1 and GAM_REMOTE_DESKTOP_CONFIG for a dedicated remote container")
	case "1":
	default:
		t.Fatal("GAM_REMOTE_DESKTOP must be 0 or 1")
	}
	path := os.Getenv("GAM_REMOTE_DESKTOP_CONFIG")
	if path == "" {
		t.Fatal("GAM_REMOTE_DESKTOP=1 requires GAM_REMOTE_DESKTOP_CONFIG")
	}
	var cfg remoteDesktopConfig
	if err := v1.DecodeDesktopJSON(privateAcceptanceFile(t, path), &cfg); err != nil {
		t.Fatalf("invalid remote desktop configuration: %v", err)
	}
	for _, file := range []string{cfg.ServerCAFile, cfg.CertificateFile, cfg.PrivateKeyFile} {
		privateAcceptanceFile(t, file)
	}
	token := strings.TrimSpace(string(privateAcceptanceFile(t, cfg.TokenFile)))
	c, err := client.NewRemote(cfg.BaseURL, token, client.RemoteTLS{
		ServerCAFile: cfg.ServerCAFile, CertificateFile: cfg.CertificateFile, PrivateKeyFile: cfg.PrivateKeyFile,
	})
	if err != nil {
		t.Fatal("cannot construct remote mTLS client from private configuration")
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	checkRemoteEditor(t, ctx, c, cfg.Target)
}

func (target remoteDesktopTarget) open(ctx context.Context, c *client.Client) (*client.StrictDesktop, v1.DesktopSession, error) {
	if err := target.validate(); err != nil {
		return nil, v1.DesktopSession{}, err
	}
	m, err := c.InspectMachine(ctx, target.MachineID)
	if err != nil {
		return nil, v1.DesktopSession{}, err
	}
	if m.ID != target.MachineID || m.Workspace != target.Workspace || m.Image != target.ImageID ||
		m.Backend != "container" || m.State != v1.Running || m.OS != "linux" {
		return nil, v1.DesktopSession{}, errors.New("remote machine does not match the authorized running Linux container")
	}
	d, err := c.DiscoverDesktops(ctx, m.ID)
	if err != nil {
		return nil, v1.DesktopSession{}, err
	}
	if len(d.Desktops) != 0 || len(d.Displays) != 0 {
		return nil, v1.DesktopSession{}, errors.New("expected an idle private desktop target")
	}
	req := desktopRequest(target.AppID)
	req.Require.Actions = []v1.DesktopActionSpec{{Kind: "click", CoordSpace: "frame", Button: "left"}, {Kind: "type"}}
	if err := d.Match(req); err != nil {
		return nil, v1.DesktopSession{}, err
	}
	return c.OpenStrictDesktop(ctx, m.ID, req)
}

func checkRemoteEditor(t *testing.T, ctx context.Context, c *client.Client, target remoteDesktopTarget) {
	t.Helper()
	start := time.Now()
	h, state, err := target.open(ctx, c)
	if err != nil {
		t.Fatalf("cannot open the pinned private desktop: %v", err)
	}
	// Only the SDK handle from a verified 201 may be closed, and only once.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := h.Close(cleanup); err != nil {
			t.Errorf("close private desktop: %v", err)
			return
		}
		if list, err := c.DiscoverDesktops(cleanup, target.MachineID); err != nil || len(list.Desktops) != 0 {
			t.Errorf("expected an empty desktop list after close: %v", err)
		}
	}()
	f := &strictFixture{ctx: ctx, local: c}
	f.ID = target.MachineID
	s := &strictEditor{strictFixture: f, handle: h, state: state}
	s.observe(t)
	t.Logf("%s on %s, pinned image %s, first validated frame in %s", target.AppID, target.MachineID, target.ImageID, time.Since(start))
	s.act(t, desktopClick(80, 80), "unverified")
	marker := "GAM " + rand.Text() + "\n"
	lines := numberedLines(1, 20) + "[021] 保存完成"
	s.act(t, desktopType(marker), "verified")
	s.act(t, desktopType(lines), "verified")
	s.act(t, desktopClick(60, 24), "verified")
	// Independent read-only operation in this container while the draft exists.
	// Never put the expected bytes in the operation or print unexpected contents.
	got := s.saved(t)
	if got != marker+lines {
		t.Fatal("private draft did not exactly match the unique marker and numbered UTF-8 input")
	}
	t.Logf("exact private draft readback: %d bytes, sha256:%x", len(got), sha256.Sum256([]byte(got)))
}

// The same SDK workflow runs against a real loopback mTLS CLI and a disposable
// Docker machine. The fixture never reads external endpoint configuration.
func TestRemoteDesktopAcceptanceFixture(t *testing.T) {
	switch os.Getenv("GAM_STRICT_DESKTOP") {
	case "", "0":
		t.Skip("set GAM_STRICT_DESKTOP=1 for the loopback mTLS Docker desktop fixture")
	case "1":
	default:
		t.Fatal("GAM_STRICT_DESKTOP must be 0 or 1")
	}
	binary, image := os.Getenv("GAM_SERVER_BINARY"), os.Getenv("GAM_DOCKER_DESKTOP_IMAGE")
	if binary == "" || image == "" {
		t.Fatal("GAM_STRICT_DESKTOP=1 requires GAM_SERVER_BINARY and GAM_DOCKER_DESKTOP_IMAGE")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &strictFixture{ctx: ctx, operator: key, policy: filepath.Join(privateTempDir(t), "desktop.json")}
	f.authorize(t, false)
	f.local = startDesktopTLS(t, binary, append(f.dockerArgs(image), "--desktop-policy-file", f.policy))
	defer f.remove(t, f.local)
	f.start(t, ctx, f.local, image)
	f.authorize(t, false, tkEditor, idleEditor)
	if !t.Run("rotate_operator", func(t *testing.T) { checkRemoteOperatorRotation(t, f) }) {
		return
	}
	for _, app := range []string{tkEditor, idleEditor} {
		if !t.Run(app, func(t *testing.T) {
			checkRemoteEditor(t, ctx, f.local, remoteDesktopTarget{MachineID: f.ID, Workspace: f.Workspace, ImageID: f.Image, AppID: app})
			f.reclaimed(t)
		}) {
			return
		}
	}
}

func checkRemoteOperatorRotation(t *testing.T, f *strictFixture) {
	t.Helper()
	s := f.open(t, desktopEndpoint{sdk: f.local}, tkEditor)
	stale := s.prepare(desktopType("revoked operator"))
	_, next, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.operator = next
	f.authorize(t, false, tkEditor, idleEditor)
	_, err = s.handle.Action(f.ctx, stale)
	var api *client.APIError
	if !errors.As(err, &api) || (api.Status != http.StatusForbidden && api.Status != http.StatusNotFound) || api.Detail.Delivery != v1.DesktopDeliveryNotDelivered || api.Detail.Retry == nil || *api.Detail.Retry {
		t.Fatalf("operator rotation did not stop the old action before dispatch: %v", err)
	}
	f.reclaimed(t)
	t.Logf("operator rotated with the same grants, old session rejected before dispatch (HTTP %d) and reclaimed", api.Status)
}
