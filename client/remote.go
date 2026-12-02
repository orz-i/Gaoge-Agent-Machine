package client

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

type RemoteTLS struct {
	ServerCAFile    string
	CertificateFile string
	PrivateKeyFile  string
}

// NewRemote connects to an explicitly trusted node with mutual TLS and the
// existing operator bearer token. The node certificate must match the URL.
func NewRemote(base, token string, opts RemoteTLS) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "https" {
		return nil, errors.New("remote endpoint requires HTTPS")
	}
	if opts.ServerCAFile == "" || opts.CertificateFile == "" || opts.PrivateKeyFile == "" {
		return nil, errors.New("remote TLS requires server CA and client certificate/key")
	}
	keyPEM, err := platform.ReadPrivateFile(opts.PrivateKeyFile)
	if err != nil {
		return nil, fmt.Errorf("TLS private key file must be private (%s): %w", platform.NotPrivateReason(err, "0600"), err)
	}
	pem, err := os.ReadFile(opts.ServerCAFile)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid server CA certificate")
	}
	certPEM, err := os.ReadFile(opts.CertificateFile)
	if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	c, err := New(base, token)
	if err != nil {
		return nil, err
	}
	c.tlsConfig = &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, Certificates: []tls.Certificate{pair}}
	transport, ok := c.http.Transport.(*http.Transport)
	if !ok {
		return nil, errors.New("remote HTTP transport must be *http.Transport")
	}
	transport.TLSClientConfig = c.tlsConfig.Clone()
	return c, nil
}
