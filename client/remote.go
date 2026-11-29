package client

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/url"
	"os"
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
	pem, err := os.ReadFile(opts.ServerCAFile)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid server CA certificate")
	}
	pair, err := tls.LoadX509KeyPair(opts.CertificateFile, opts.PrivateKeyFile)
	if err != nil {
		return nil, err
	}
	c, err := New(base, token)
	if err != nil {
		return nil, err
	}
	c.tlsConfig = &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: pool, Certificates: []tls.Certificate{pair}}
	c.http.Transport.(*http.Transport).TLSClientConfig = c.tlsConfig.Clone()
	return c, nil
}
