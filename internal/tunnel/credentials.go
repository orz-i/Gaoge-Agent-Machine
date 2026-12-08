// Package tunnel carries the GAM HTTP handler and optional duplex streams over
// an outbound WebSocket using Gaoge's backwards-compatible tunnel protocol.
package tunnel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

const pairingPath = "/api/v1/machines/tunnel/pair"

type Credentials struct {
	ServerURL    string `json:"serverURL"`
	NodePublicID string `json:"nodePublicID"`
	TunnelToken  string `json:"tunnelToken"`
	TunnelPath   string `json:"tunnelPath"`
}

func serverURL(raw string, allowInsecure bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("invalid tunnel server URL")
	}
	if u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("tunnel server must be an HTTP(S) origin without credentials, path, query or fragment")
	}
	if err := validateServerScheme(u, allowInsecure); err != nil {
		return nil, err
	}
	u.Path = ""
	return u, nil
}

func validateServerScheme(u *url.URL, allowInsecure bool) error {
	if u.Scheme != "https" {
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "http" || (!allowInsecure && (ip == nil || !ip.IsLoopback())) {
			return errors.New("tunnel requires HTTPS; HTTP requires a literal loopback address or --allow-insecure-http")
		}
	}
	return nil
}

func (c Credentials) websocketURL(allowInsecure bool) (string, error) {
	u, err := serverURL(c.ServerURL, allowInsecure)
	if err != nil {
		return "", err
	}
	if c.NodePublicID == "" || c.TunnelToken == "" || strings.ContainsAny(c.NodePublicID+c.TunnelToken, " \t\r\n") {
		return "", errors.New("invalid tunnel credentials")
	}
	p, err := url.ParseRequestURI(c.TunnelPath)
	if err != nil || !strings.HasPrefix(c.TunnelPath, "/") || strings.HasPrefix(c.TunnelPath, "//") || p.IsAbs() || p.Host != "" || p.RawQuery != "" || p.Fragment != "" {
		return "", errors.New("invalid tunnel path")
	}
	u.Path, u.RawPath = p.Path, p.RawPath
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	return u.String(), nil
}

// Validate checks the saved credentials against the current transport policy.
func (c Credentials) Validate(allowInsecure bool) error {
	_, err := c.websocketURL(allowInsecure)
	return err
}

// PairingMachine reports a configured machine, not an inferred host capability.
type PairingMachine struct {
	ID           string `json:"id"`
	Backend      string `json:"backend"`
	State        string `json:"state"`
	Terminal     bool   `json:"terminal"`
	Browser      bool   `json:"browser"`
	Desktop      bool   `json:"desktop"`
	OS           string `json:"os,omitempty"`
	Arch         string `json:"arch,omitempty"`
	DefaultShell string `json:"defaultShell,omitempty"`
}

// Capabilities describes the enabled backends and machines at enrollment time.
type Capabilities struct {
	Backends     []string
	Machines     []PairingMachine
	OS           string `json:"os,omitempty"`
	Arch         string `json:"arch,omitempty"`
	DefaultShell string `json:"defaultShell,omitempty"`
}

// Pair performs the one-time token exchange. It never follows redirects or
// includes a server response body (which may contain secrets) in diagnostics.
func Pair(ctx context.Context, endpoint, token, name string, allowInsecure bool) (Credentials, error) {
	return PairWithCapabilities(ctx, endpoint, token, name, allowInsecure, Capabilities{
		Backends: []string{"local"},
		Machines: []PairingMachine{{ID: "local", Backend: "local", State: "running", Terminal: true}},
	})
}

// PairWithCapabilities exchanges a token while reporting explicitly enabled
// capabilities. Pair retains its local-only behavior for existing callers.
func PairWithCapabilities(ctx context.Context, endpoint, token, name string, allowInsecure bool, capabilities Capabilities) (Credentials, error) {
	u, err := serverURL(endpoint, allowInsecure)
	if err != nil {
		return Credentials{}, err
	}
	if token == "" {
		return Credentials{}, errors.New("pairing token is required")
	}
	hostname, err := os.Hostname()
	if err != nil {
		return Credentials{}, err
	}
	request := struct {
		PairingToken string           `json:"pairingToken"`
		Name         string           `json:"name,omitempty"`
		Hostname     string           `json:"hostname"`
		Backends     []string         `json:"backends"`
		Machines     []PairingMachine `json:"machines"`
		OS           string           `json:"os,omitempty"`
		Arch         string           `json:"arch,omitempty"`
		DefaultShell string           `json:"defaultShell,omitempty"`
	}{
		PairingToken: token, Name: name, Hostname: hostname,
		Backends: capabilities.Backends, Machines: capabilities.Machines,
		OS: capabilities.OS, Arch: capabilities.Arch, DefaultShell: capabilities.DefaultShell,
	}
	data, err := json.Marshal(request)
	if err != nil {
		return Credentials{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String()+pairingPath, bytes.NewReader(data))
	if err != nil {
		return Credentials{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return Credentials{}, fmt.Errorf("pair tunnel: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // Pairing result takes precedence over response cleanup.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Credentials{}, fmt.Errorf("pair tunnel: HTTP %d", resp.StatusCode)
	}
	var envelope struct {
		Data struct {
			NodePublicID string `json:"nodePublicID"`
			TunnelToken  string `json:"tunnelToken"`
			TunnelPath   string `json:"tunnelPath"`
		} `json:"data"`
	}
	decoder := json.NewDecoder(io.LimitReader(resp.Body, 64<<10))
	if err := decoder.Decode(&envelope); err != nil {
		return Credentials{}, errors.New("invalid tunnel pairing response")
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return Credentials{}, errors.New("invalid tunnel pairing response")
	}
	c := Credentials{u.String(), envelope.Data.NodePublicID, envelope.Data.TunnelToken, envelope.Data.TunnelPath}
	if _, err := c.websocketURL(allowInsecure); err != nil {
		return Credentials{}, err
	}
	return c, nil
}

// SaveCredentials syncs an exclusively created private file before publishing
// it by rename. Windows applies the owner DACL before writing the secret.
func SaveCredentials(name string, credentials Credentials) error {
	if _, err := credentials.websocketURL(true); err != nil {
		return err
	}
	data, err := json.Marshal(credentials)
	if err != nil {
		return err
	}
	return platform.WritePrivateFile(name, append(data, '\n'))
}

func LoadCredentials(name string) (credentials Credentials, err error) {
	f, err := os.Open(name)
	if err != nil {
		return credentials, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if err := platform.CheckPrivateFile(f); err != nil {
		return credentials, fmt.Errorf("tunnel credentials must be private: %w", err)
	}
	data, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
	if err != nil {
		return credentials, err
	}
	if len(data) > 64<<10 || json.Unmarshal(data, &credentials) != nil {
		return Credentials{}, errors.New("invalid tunnel credentials file")
	}
	if _, err := credentials.websocketURL(true); err != nil {
		return Credentials{}, err
	}
	return credentials, nil
}
