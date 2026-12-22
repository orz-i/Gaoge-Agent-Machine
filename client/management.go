package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// HealthInfo contains only public service capabilities; it does not establish
// instance identity or grant access to a local runtime.
type HealthInfo struct {
	Status       string `json:"status"`
	OS           string `json:"os"`
	Arch         string `json:"arch"`
	DefaultShell string `json:"defaultShell"`
}

func (c *Client) Health(ctx context.Context) (info HealthInfo, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/healthz", nil)
	if err != nil {
		return info, err
	}
	// Do not send the management bearer to the public health endpoint.
	resp, err := c.http.Do(req)
	if err != nil {
		return info, err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	const limit = 16 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || resp.StatusCode != http.StatusOK || len(body) > limit || json.Unmarshal(body, &info) != nil || info.Status != "ok" || info.OS == "" || info.Arch == "" || info.DefaultShell == "" {
		return HealthInfo{}, errors.New("invalid GAM health response")
	}
	return info, nil
}

// ProbeOperationProtocol asks the authenticated endpoint for its exact operation
// revision. A healthy listener is not evidence of protocol compatibility.
func (c *Client) ProbeOperationProtocol(ctx context.Context) (v1.OperationProtocol, error) {
	var report v1.OperationProtocol
	err := c.managementReport(ctx, "/management/protocol", &report)
	return report, err
}

// ValidateManagementStatus checks the semantics of a saved or live report.
func ValidateManagementStatus(s v1.ConnectStatus) error {
	if err := v1.RequireOperationRevision(s.OperationRevision); err != nil {
		return err
	}
	if s.Version != 1 || s.InstanceID == "" || s.PID <= 0 || s.StartedAt.IsZero() || s.UpdatedAt.IsZero() {
		return errors.New("invalid management status")
	}
	switch s.TunnelState {
	case v1.TunnelConnecting, v1.TunnelConnected, v1.TunnelDisconnected, v1.TunnelStopped:
	default:
		return errors.New("invalid management tunnel state")
	}
	if s.LocalAPI.Listening || s.LocalAPI.Address != "" {
		ap, err := netip.ParseAddrPort(s.LocalAPI.Address)
		if err != nil || ap.Port() == 0 || ap.Addr().Zone() != "" || !ap.Addr().Unmap().IsLoopback() {
			return errors.New("invalid management listener address")
		}
	}
	return nil
}

// VerifyLocalInstance compares the authenticated reply against the private saved
// identity. A PID or listening port alone is not evidence of a live instance.
func (c *Client) VerifyLocalInstance(ctx context.Context, saved v1.ConnectStatus) (v1.ConnectStatus, error) {
	if err := ValidateManagementStatus(saved); err != nil {
		return v1.ConnectStatus{}, err
	}
	if !saved.ProcessRunning || !saved.LocalAPI.Listening || c.base != "http://"+saved.LocalAPI.Address {
		return v1.ConnectStatus{}, errors.New("invalid saved local runtime")
	}
	live, err := c.ManagementStatus(ctx)
	if err != nil {
		if errors.Is(err, v1.ErrOperationRevision) {
			return v1.ConnectStatus{}, v1.ErrOperationRevision
		}
		if ctx.Err() != nil {
			return v1.ConnectStatus{}, ctx.Err()
		}
		// The server's error body is not trusted and might echo a credential.
		return v1.ConnectStatus{}, errors.New("cannot verify local GAM status")
	}
	if ValidateManagementStatus(live) != nil || !live.ProcessRunning || !live.LocalAPI.Listening || live.InstanceID != saved.InstanceID || live.PID != saved.PID || !live.StartedAt.Equal(saved.StartedAt) || live.LocalAPI.Address != saved.LocalAPI.Address {
		return v1.ConnectStatus{}, errors.New("local status belongs to a different runtime; reload metadata")
	}
	return live, nil
}

// ShutdownLocalInstance fences the shutdown to the verified instance even if
// a different runtime takes the same listener between the GET and POST.
func (c *Client) ShutdownLocalInstance(ctx context.Context, saved v1.ConnectStatus) (err error) {
	live, err := c.VerifyLocalInstance(ctx, saved)
	if err != nil {
		return err
	}
	req, err := c.newRequest(ctx, http.MethodPost, "/management/shutdown", "", nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-GAM-Instance-ID", live.InstanceID)
	req.Header.Set("X-GAM-PID", strconv.Itoa(live.PID))
	req.Header.Set("X-GAM-Started-At", live.StartedAt.Format(time.RFC3339Nano))
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if resp.StatusCode != http.StatusAccepted {
		return errors.New("local shutdown request was rejected")
	}
	return nil
}
