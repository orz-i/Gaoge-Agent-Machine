package integration

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// TestRemoteDockerNode exercises an actual non-loopback listener inside a
// disposable Linux Docker node. The host connects via a loopback-only
// published port. This is cross-network OS validation, not a second physical
// device. Only the fixture binary is mounted. The node has no Docker socket.
func TestRemoteDockerNode(t *testing.T) {
	image, binary := os.Getenv("GAM_REMOTE_DOCKER_IMAGE"), os.Getenv("GAM_REMOTE_LINUX_BINARY")
	if image == "" || binary == "" {
		t.Skip("set GAM_REMOTE_DOCKER_IMAGE and GAM_REMOTE_LINUX_BINARY")
	}
	binary, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	serverDir, clientDir := filepath.Join(root, "server"), filepath.Join(root, "client")
	for _, dir := range []string{serverDir, clientDir} {
		if err := platform.MkdirAllPrivate(dir); err != nil {
			t.Fatal(err)
		}
	}
	serverCA := makeCA(t, clientDir, "node-ca")
	clientCA := makeCA(t, clientDir, "operator-ca")
	issue(t, serverDir, "node", serverCA, true)
	cc, ck := issue(t, clientDir, "operator", clientCA, false)
	otherCA := makeCA(t, clientDir, "untrusted-ca")
	wc, wk := issue(t, clientDir, "untrusted-operator", otherCA, false)
	pem, err := os.ReadFile(clientCA.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(serverDir, "operator-ca.pem"), pem, 0o600); err != nil {
		t.Fatal(err)
	}
	var raw [32]byte
	rand.Read(raw[:])
	token := hex.EncodeToString(raw[:])
	if err := os.WriteFile(filepath.Join(serverDir, "token"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	// Even explicit shared-host permission on this disposable Linux node
	// cannot establish an exclusive login, display or input domain.
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := json.Marshal(map[string]any{"version": 1, "operatorPublicKey": public, "interactive": []string{"shared"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(serverDir, "desktop.json"), policy, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("fixture docker %s: %v: %s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	name := "gam-remote-node-" + rand.Text()
	// Cleanup uses the unique test-created container name even on failures.
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		if out, err := exec.CommandContext(cleanup, "docker", "rm", "-f", name).CombinedOutput(); err != nil && !strings.Contains(string(out), "No such container") {
			t.Errorf("fixture cleanup: %v: %s", err, out)
		}
	})
	docker("run", "--pull=never", "-d", "--name", name, "--init", "--network", "bridge",
		"--publish", "127.0.0.1::8787", "--cap-drop", "ALL", "--security-opt", "no-new-privileges:true",
		"--memory", "512m", "--pids-limit", "128", "--label", "org.gaoge.gam.test=remote-node",
		"--mount", "type=bind,source="+binary+",target=/fixture/gam,readonly",
		image, "sleep", "infinity")
	// Create the files as the node user. A host bind or docker cp can expose
	// foreign ownership or modes that the unprivileged node cannot repair.
	docker("exec", name, "mkdir", "-m", "700", "/fixture/credentials")
	for _, file := range []string{"node.pem", "node.key", "operator-ca.pem", "token", "desktop.json"} {
		data, err := os.ReadFile(filepath.Join(serverDir, file))
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, "docker", "exec", "-i", name, "/bin/sh", "-c",
			`umask 077 && exec cat > "$1"`, "gam-node", "/fixture/credentials/"+file)
		cmd.Stdin = bytes.NewReader(data)
		if err := cmd.Run(); err != nil {
			t.Fatalf("install private node %s: %v", file, err)
		}
	}
	ip := docker("inspect", "--format", "{{.NetworkSettings.Networks.bridge.IPAddress}}", name)
	if parsed := net.ParseIP(ip); parsed == nil || !parsed.IsPrivate() || parsed.IsLoopback() {
		t.Fatalf("expected a non-loopback private node address, got %q", ip)
	}
	published := docker("port", name, "8787/tcp")
	host, _, err := net.SplitHostPort(published)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("unexpected host publication %q: %v", published, err)
	}
	base := "https://" + published
	docker("exec", name, "mkdir", "-m", "700", "/tmp/gam-node-workspace", "/tmp/gam-node-state")
	opts := client.RemoteTLS{ServerCAFile: serverCA.path, CertificateFile: cc, PrivateKeyFile: ck}
	makeClient := func() *client.Client {
		t.Helper()
		c, err := client.NewRemote(base, token, opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(c.Close)
		return c
	}
	startNode := func() (func(), *client.Client) {
		t.Helper()
		cmd := exec.CommandContext(ctx, "docker", "exec", name, "/bin/sh", "-c",
			"echo $$ > /tmp/gam-node-server.pid; exec \"$@\"", "gam-node",
			"/fixture/gam", "serve", "--listen", net.JoinHostPort(ip, "8787"),
			"--token-file", "/fixture/credentials/token", "--workspace", "/tmp/gam-node-workspace",
			"--disable-browser", "--allow-host-desktop", "--desktop-policy-file", "/fixture/credentials/desktop.json",
			"--state-dir", "/tmp/gam-node-state", "--tls-cert", "/fixture/credentials/node.pem",
			"--tls-key", "/fixture/credentials/node.key", "--client-ca", "/fixture/credentials/operator-ca.pem")
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		c := makeClient()
		deadline := time.Now().Add(10 * time.Second)
		for {
			attempt, stop := context.WithTimeout(ctx, 500*time.Millisecond)
			ms, err := c.ListMachines(attempt)
			stop()
			if err == nil && len(ms) == 1 && ms[0].ID == "local" {
				break
			}
			select {
			case err := <-done:
				t.Fatalf("remote node exited before readiness: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(100 * time.Millisecond):
			}
			if time.Now().After(deadline) {
				t.Fatalf("remote node not ready: %v", err)
			}
		}
		stopped := false
		stopNode := func() {
			t.Helper()
			if stopped {
				return
			}
			stopped = true
			c.Close()
			docker("exec", name, "/bin/sh", "-c", "kill -TERM \"$(cat /tmp/gam-node-server.pid)\"")
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("remote node shutdown: %v", err)
				}
			case <-time.After(12 * time.Second):
				t.Fatal("remote node did not shut down")
			}
		}
		return stopNode, c
	}
	stopNode, c := startNode()
	defer func() { stopNode() }()
	t.Logf("client=%s/%s; remote=linux; private listener=%s; host publication is loopback-only", runtime.GOOS, runtime.GOARCH, ip)
	bad, err := client.NewRemote(base, "invalid-token", opts)
	if err != nil {
		t.Fatal(err)
	}
	defer bad.Close()
	_, err = bad.ListMachines(ctx)
	checkStatus(t, err, 401)
	// Use the correct server trust but a certificate from the wrong client
	// CA, so the rejection proves the node's client identity check.
	badCert, err := client.NewRemote(base, token, client.RemoteTLS{ServerCAFile: serverCA.path, CertificateFile: wc, PrivateKeyFile: wk})
	if err != nil {
		t.Fatal(err)
	}
	defer badCert.Close()
	if _, err = badCert.ListMachines(ctx); err == nil {
		t.Fatal("untrusted client certificate accepted")
	}
	if !t.Run("local_rejects_isolated", func(t *testing.T) {
		checkRemoteNodeDesktop(t, ctx, c, base, token, serverCA, opts)
	}) {
		return
	}

	testFiles(t, ctx, c, "local")
	testPTY(t, ctx, c, "local", "linux")
	req := machine.OperationRequest{Commands: []machine.Command{{Args: []string{"/bin/sh", "-c", "printf x >> remote-count; uname -s; printf first; sleep 3; printf second; printf diagnostic >&2; exit 7"}}}}
	r, err := c.SubmitOperation(ctx, "local", "cross-node-reconnect", req)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := c.Events(ctx, "local", r.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	offset, first := awaitOutput(t, stream, "first")
	closeTestResource(t, stream)
	stopNode()
	stopNode, c = startNode()
	again, err := c.SubmitOperation(ctx, "local", r.ID, req)
	if err != nil || !again.AcceptedAt.Equal(r.AcceptedAt) {
		t.Fatalf("dedupe after node restart: %+v %v", again, err)
	}
	stream, err = c.Events(ctx, "local", r.ID, offset, 0)
	if err != nil {
		t.Fatal(err)
	}
	rest, stderr, receipt := readToTerminal(t, stream)
	closeTestResource(t, stream)
	if first+rest != "Linux\nfirstsecond" || stderr != "diagnostic" || receipt.ExitCode == nil || *receipt.ExitCode != 7 || receipt.State != machine.OperationFailed {
		t.Fatalf("remote output or receipt: %q %q %+v", first+rest, stderr, receipt)
	}
	var count bytes.Buffer
	if _, err = c.Download(ctx, "local", "remote-count", &count); err != nil || count.String() != "x" {
		t.Fatalf("remote side effect repeated: %q %v", count.String(), err)
	}
	long := machine.OperationRequest{Commands: []machine.Command{{Args: []string{"/bin/sh", "-c", "printf ready; sleep 30; printf late > cancel-late"}}}}
	if _, err = c.SubmitOperation(ctx, "local", "cross-node-cancel", long); err != nil {
		t.Fatal(err)
	}
	stream, err = c.Events(ctx, "local", "cross-node-cancel", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	awaitOutput(t, stream, "ready")
	closeTestResource(t, stream)
	r, err = c.CancelOperation(ctx, "local", "cross-node-cancel")
	if err != nil || r.State != machine.OperationCancelled || r.ExitCode == nil || *r.ExitCode != -1 {
		t.Fatalf("remote cancellation: %+v %v", r, err)
	}
	_, err = c.Download(ctx, "local", "cancel-late", io.Discard)
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 404 {
		t.Fatal(fmt.Errorf("unexpected cancelled output: %w", err))
	}
	t.Log("cross-network mTLS, files, PTY, Linux operation, SSE offset reconnect, dedupe and cancel passed")
}
