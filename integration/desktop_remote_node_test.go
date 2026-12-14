package integration

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

// This runs only against the freshly created Linux node in TestRemoteDockerNode.
// Check the wire as well as the SDK, which stops at discovery on a mismatch.
func checkRemoteNodeDesktop(t *testing.T, ctx context.Context, c *client.Client, base, token string, ca testCA, opts client.RemoteTLS) {
	t.Helper()
	pair, err := tls.LoadX509KeyPair(opts.CertificateFile, opts.PrivateKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca.cert)
	wire := &http.Client{
		Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{pair},
		}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer wire.CloseIdleConnections()
	exchange := func(method, suffix string, body []byte, status int, result any) {
		t.Helper()
		url := base + v1.Prefix + "/machines/local/desktops" + suffix
		req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.GetBody = nil
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(v1.ContentDigestHeader, v1.DesktopContentDigest(body))
		}
		res, err := wire.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer closeTestResource(t, res.Body)
		data, err := io.ReadAll(io.LimitReader(res.Body, 4097))
		if err != nil || len(data) > 4096 || res.StatusCode != status {
			t.Fatalf("%s %s: expected HTTP %d, got %d: %v", method, suffix, status, res.StatusCode, err)
		}
		if err := v1.DecodeDesktopJSON(data, result); err != nil {
			t.Fatal(err)
		}
	}
	checkEmpty := func() {
		t.Helper()
		var d v1.DesktopDiscovery
		exchange(http.MethodGet, "?include=capabilities", nil, http.StatusOK, &d)
		if d.Capabilities == nil || len(d.Capabilities)+len(d.Displays)+len(d.Desktops) != 0 {
			t.Fatal("unexpected desktop capability, display or session on the Linux node")
		}
		if list, err := c.ListDesktops(ctx, "local"); err != nil || len(list) != 0 {
			t.Fatalf("unexpected ordinary desktop listing: %v", err)
		}
	}
	checkEmpty()
	for _, req := range []v1.DesktopStrictCreate{
		desktopRequest(tkEditor),
		{DisplayID: "d1", Require: v1.DesktopProfile{
			Target: "interactive", InputPolicy: "isolated", Observations: []string{"screenshot"}, Actions: []v1.DesktopActionSpec{{Kind: "type"}},
		}},
	} {
		if h, _, err := c.OpenStrictDesktop(ctx, "local", req); h != nil || !errors.Is(err, v1.ErrCapabilityUnavailable) {
			t.Fatalf("SDK negotiated remote local as %s isolated: %v", req.Require.Target, err)
		}
		body, err := v1.EncodeDesktopJSON(req)
		if err != nil {
			t.Fatal(err)
		}
		var detail v1.Error
		exchange(http.MethodPost, "/strict", body, http.StatusConflict, &detail)
		if detail.Code != v1.CodeCapabilityUnavailable || detail.Delivery != v1.DesktopDeliveryNotDelivered || detail.Retry == nil || *detail.Retry {
			t.Fatalf("missing pre-dispatch refusal for %s: %s %s", req.Require.Target, detail.Code, detail.Delivery)
		}
		checkEmpty()
		t.Logf("remote local %s isolated: 409 %s, %s, retry=false, zero sessions", req.Require.Target, detail.Code, detail.Delivery)
	}
}
