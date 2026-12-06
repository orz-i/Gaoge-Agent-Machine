// Package tunnel carries the GAM HTTP handler over an outbound WebSocket using
// Gaoge's frozen reverse tunnel protocol v1.
package tunnel

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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
	if u.Scheme != "https" {
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "http" || (!allowInsecure && (ip == nil || !ip.IsLoopback())) {
			return nil, errors.New("tunnel requires HTTPS; HTTP requires a literal loopback address or --allow-insecure-http")
		}
	}
	u.Path = ""
	return u, nil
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

type pairingMachine struct {
	ID       string `json:"id"`
	Backend  string `json:"backend"`
	State    string `json:"state"`
	Terminal bool   `json:"terminal"`
	Browser  bool   `json:"browser"`
	Desktop  bool   `json:"desktop"`
}

// Pair performs the one-time token exchange. It never follows redirects or
// includes a server response body (which may contain secrets) in diagnostics.
func Pair(ctx context.Context, endpoint, token, name string, allowInsecure bool) (Credentials, error) {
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
		Machines     []pairingMachine `json:"machines"`
	}{token, name, hostname, []string{"local"}, []pairingMachine{{ID: "local", Backend: "local", State: "running", Terminal: true}}}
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
func SaveCredentials(name string, credentials Credentials) (err error) {
	if _, err := credentials.websocketURL(true); err != nil {
		return err
	}
	name, err = filepath.Abs(name)
	if err != nil {
		return err
	}
	parent := filepath.Dir(name)
	if err := platform.MkdirAllPrivate(parent); err != nil {
		return err
	}
	var token [16]byte
	rand.Read(token[:])
	tmp := filepath.Join(parent, ".gam-tunnel-"+hex.EncodeToString(token[:]))
	f, err := platform.CreatePrivateFile(tmp)
	if err != nil {
		return err
	}
	defer func() {
		if cleanupErr := os.Remove(tmp); !errors.Is(cleanupErr, os.ErrNotExist) {
			err = errors.Join(err, cleanupErr)
		}
	}()
	err = platform.CheckPrivateFile(f)
	if err == nil {
		err = json.NewEncoder(f).Encode(credentials)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, name)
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
