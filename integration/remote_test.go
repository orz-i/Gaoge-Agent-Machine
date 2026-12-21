package integration

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	path string
}

func certFile(t *testing.T, path, typ string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

func serial(t *testing.T) *big.Int {
	t.Helper()
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func makeCA(t *testing.T, dir, name string) testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: serial(t), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+".pem")
	certFile(t, path, "CERTIFICATE", der)
	return testCA{cert, key, path}
}

func issue(t *testing.T, dir, name string, ca testCA, server bool) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: serial(t), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	if server {
		cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		cert.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
	} else {
		cert.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cp, kp := filepath.Join(dir, name+".pem"), filepath.Join(dir, name+".key")
	certFile(t, cp, "CERTIFICATE", der)
	certFile(t, kp, "PRIVATE KEY", keyDER)
	return cp, kp
}

func TestRemoteService(t *testing.T) {
	binary := os.Getenv("GAM_SERVER_BINARY")
	if binary == "" {
		t.Skip("set GAM_SERVER_BINARY to run cross-process mTLS test")
	}
	args, token := computerServiceArgs(t)
	dir := filepath.Join(t.TempDir(), "credentials")
	if err := platform.MkdirAllPrivate(dir); err != nil {
		t.Fatal(err)
	}
	serverCA := makeCA(t, dir, "server-ca")
	clientCA := makeCA(t, dir, "client-ca")
	otherCA := makeCA(t, dir, "other-ca")
	sc, sk := issue(t, dir, "server", serverCA, true)
	cc, ck := issue(t, dir, "client", clientCA, false)
	wc, wk := issue(t, dir, "untrusted-client", otherCA, false)
	args = append(args, "--tls-cert", sc, "--tls-key", sk, "--client-ca", clientCA.path)
	opts := client.RemoteTLS{ServerCAFile: serverCA.path, CertificateFile: cc, PrivateKeyFile: ck}
	factory := func(base string) (*client.Client, error) { return client.NewRemote(base, token, opts) }
	p := startServiceWith(t, binary, args, "https", factory)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	c := p.client
	ms, err := c.ListMachines(ctx)
	if err != nil || len(ms) != 1 || ms[0].ID != "local" {
		t.Fatalf("approved node: %+v %v", ms, err)
	}
	bad, err := client.NewRemote(p.url, token, client.RemoteTLS{ServerCAFile: serverCA.path, CertificateFile: wc, PrivateKeyFile: wk})
	if err != nil {
		t.Fatal(err)
	}
	defer bad.Close()
	if _, err = bad.ListMachines(ctx); err == nil {
		t.Fatal("untrusted client certificate accepted")
	}
	badServer, err := client.NewRemote(p.url, token, client.RemoteTLS{ServerCAFile: otherCA.path, CertificateFile: cc, PrivateKeyFile: ck})
	if err != nil {
		t.Fatal(err)
	}
	defer badServer.Close()
	if _, err = badServer.ListMachines(ctx); err == nil {
		t.Fatal("untrusted server certificate accepted")
	}
	badToken, err := client.NewRemote(p.url, "bad-token", opts)
	if err != nil {
		t.Fatal(err)
	}
	defer badToken.Close()
	_, err = badToken.ListMachines(ctx)
	checkStatus(t, err, 401)
	term, err := c.OpenTerminal(ctx, "local", machine.Command{Args: localScript("printf tls-pty", "echo tls-pty")}, machine.TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, term)
	var out strings.Builder
	for {
		msg, err := term.Next()
		if err != nil {
			t.Fatal(err)
		}
		out.Write(msg.Data)
		if msg.Type == "exit" {
			if msg.Result == nil || msg.Result.ExitCode != 0 {
				t.Fatalf("PTY result: %+v", msg)
			}
			break
		}
	}
	// ConPTY adds VT sequences around the output of a Windows console.
	if out.String() != "tls-pty" && (runtime.GOOS != "windows" || !strings.Contains(out.String(), "tls-pty")) {
		t.Fatalf("TLS terminal: %q", out.String())
	}
	req := machine.OperationRequest{Commands: []machine.Command{{Args: localScript("printf first; sleep 1; printf second",
		"<nul set /p =first& ping -n 2 127.0.0.1 >nul& <nul set /p =second& exit 0")}}}
	r, err := c.SubmitOperation(ctx, "local", "tls-reconnect", req)
	if err != nil {
		t.Fatal(err)
	}
	p.stop(t)
	p = startServiceWith(t, binary, args, "https", factory)
	c = p.client
	again, err := c.SubmitOperation(ctx, "local", "tls-reconnect", req)
	if err != nil || !again.AcceptedAt.Equal(r.AcceptedAt) {
		t.Fatalf("TLS reconnect: %+v %v", again, err)
	}
	stream, err := c.Events(ctx, "local", "tls-reconnect", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, stream)
	text, _, result := readToTerminal(t, stream)
	if text != "firstsecond" || result.State != machine.OperationSucceeded {
		t.Fatalf("TLS recovered operation: %q %+v", text, result)
	}
}
