package connectstate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// LiveStatus verifies a saved instance through its authenticated loopback API.
// It never follows redirects, uses a proxy, or infers liveness from a saved PID.
func LiveStatus(ctx context.Context, dir string, saved v1.ConnectStatus) (v1.ConnectStatus, error) {
	if !saved.LocalAPI.Listening {
		return v1.ConnectStatus{}, errors.New("saved local API is not listening")
	}
	if err := ValidateLocalAddress(saved.LocalAPI.Address); err != nil {
		return v1.ConnectStatus{}, err
	}
	token, err := LoadToken(dir)
	if err != nil {
		return v1.ConnectStatus{}, err
	}
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport, Timeout: 2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+saved.LocalAPI.Address+"/v1/management/status", nil)
	if err != nil {
		return v1.ConnectStatus{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return v1.ConnectStatus{}, err
	}
	defer resp.Body.Close() //nolint:errcheck // Read-only response cleanup after a bounded decode.
	var live v1.ConnectStatus
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&live) != nil {
		return v1.ConnectStatus{}, errors.New("local status request failed")
	}
	if live.Version != 1 || live.InstanceID != saved.InstanceID || live.PID != saved.PID || !live.StartedAt.Equal(saved.StartedAt) || live.LocalAPI.Address != saved.LocalAPI.Address {
		return v1.ConnectStatus{}, errors.New("local status belongs to a different runtime; reload metadata")
	}
	return live, nil
}

// RequestShutdown asks a running authenticated local GAM listener to shut down.
// The private token is sent only in the loopback Authorization header.
func RequestShutdown(ctx context.Context, dir string) error {
	saved, err := LoadRuntime(dir)
	if err != nil {
		return err
	}
	live, err := LiveStatus(ctx, dir, saved)
	if err != nil {
		return err
	}
	if !live.ProcessRunning || !live.LocalAPI.Listening {
		return errors.New("saved GAM runtime is not running")
	}
	token, err := LoadToken(dir)
	if err != nil {
		return err
	}
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+saved.LocalAPI.Address+"/v1/management/shutdown", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GAM-Instance-ID", live.InstanceID)
	req.Header.Set("X-GAM-PID", strconv.Itoa(live.PID))
	req.Header.Set("X-GAM-Started-At", live.StartedAt.Format(time.RFC3339Nano))
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // Only the status code is needed.
	if resp.StatusCode != http.StatusAccepted {
		return errors.New("local shutdown request was rejected")
	}
	return nil
}
