package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

// loadRemoteTLS enables direct, explicitly enrolled private-node access.
// No enrollment service, generated credentials or public listener is created.
func loadRemoteTLS(certFile, keyFile, clientCA string) (*tls.Config, error) {
	if certFile == "" && keyFile == "" && clientCA == "" {
		return nil, nil
	}
	if certFile == "" || keyFile == "" || clientCA == "" {
		return nil, errors.New("TLS requires certificate, key and client CA together")
	}
	keyPEM, err := platform.ReadPrivateFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("TLS private key file must be private (%s): %w", platform.NotPrivateReason(err, "0600"), err)
	}
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}
	pem, err := os.ReadFile(clientCA)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid client CA certificate")
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{pair}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}, nil
}

func listenPrivateTLS(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(host)
	if ip == nil || (!ip.IsLoopback() && !ip.IsPrivate()) {
		return nil, errors.New("TLS listener requires an explicit private or loopback IP address")
	}
	return net.Listen("tcp", addr)
}
