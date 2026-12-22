package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

// API never starts GAM, handles tunnel credentials or implements host behavior.
type API interface {
	VerifyAdmission(context.Context) error
	Read(context.Context) Snapshot
	OpenTerminal(context.Context, string, int, int) (*TerminalConn, error)
	Close()
}

type gamAPI struct {
	profile Profile
	client  *client.Client
}

func NewGAM(profile Profile) (API, error) {
	// Profiles can only be constructed through NewProfile, but reject the zero
	// value here as well. client.New enforces the shared client endpoint policy.
	c, err := client.New(profile.info.Endpoint, profile.token)
	if err != nil {
		return nil, errors.New("无法创建 GAM 客户端，请检查连接设置")
	}
	return &gamAPI{profile: profile, client: c}, nil
}

var (
	errAdmissionAuth         = errors.New("GAM authentication failed")
	errAdmissionStatus       = errors.New("cannot verify GAM management status")
	errAdmissionStopped      = errors.New("GAM process is not running")
	errAdmissionNotListening = errors.New("GAM local API is not listening")
)

// Connect-mode services have an authenticated status document. Bare servers
// intentionally omit that route, but must still prove the exact revision via
// the authenticated protocol endpoint. Never fall back on a rejected report.
func (g *gamAPI) VerifyAdmission(ctx context.Context) error {
	status, err := g.client.ManagementStatus(ctx)
	if err == nil {
		err = client.ValidateManagementStatus(status)
		if err == nil {
			switch {
			case !status.ProcessRunning:
				return errAdmissionStopped
			case !status.LocalAPI.Listening:
				return errAdmissionNotListening
			}
		}
	} else {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			_, err = g.client.ProbeOperationProtocol(ctx)
		}
	}
	var apiErr *client.APIError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, v1.ErrOperationRevision):
		return v1.ErrOperationRevision
	case errors.As(err, &apiErr) && (apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden):
		return errAdmissionAuth
	case ctx.Err() != nil:
		return ctx.Err()
	default:
		return errAdmissionStatus
	}
}

// Only allowlisted diagnostics reach the UI: neither upstream errors, server
// responses, credentials nor paths are rendered.
func ConnectionErrorMessage(err error) string {
	switch {
	case errors.Is(err, v1.ErrOperationRevision):
		return fmt.Sprintf("GAM 操作协议修订不兼容，需要修订 %d；未切换连接", v1.OperationWireRevision)
	case errors.Is(err, errAdmissionAuth):
		return "GAM 身份验证失败；未切换连接"
	case errors.Is(err, errAdmissionStopped):
		return "GAM 进程已停止；未切换连接"
	case errors.Is(err, errAdmissionNotListening):
		return "GAM 本地 API 未监听；未切换连接"
	default:
		return "无法应用连接，请检查连接设置后重试"
	}
}

func (g *gamAPI) Close() {
	g.client.Close()
}

func (g *gamAPI) OpenTerminal(ctx context.Context, id string, cols, rows int) (*TerminalConn, error) {
	return OpenTerminal(ctx, g.client, id, cols, rows)
}

func (g *gamAPI) Read(ctx context.Context) Snapshot {
	status := make(chan Status, 1)
	go func() { status <- g.readStatus(ctx) }()
	machines, err := g.client.ListMachines(ctx)
	machinesDoneAt := time.Now()

	snapshot := Snapshot{Status: <-status}
	if err != nil {
		snapshot.MachineError = safeRequestError(err)
		if snapshot.Status.LastError == "" {
			snapshot.Status.LastError = snapshot.MachineError
			snapshot.Status.LastErrorAt = machinesDoneAt
		}
		return snapshot
	}
	snapshot.MachinesAt = machinesDoneAt
	if len(machines) == 0 {
		return snapshot
	}
	snapshot.Machines = make([]Machine, len(machines))
	for i, m := range machines {
		snapshot.Machines[i] = Machine{
			ID: g.profile.redact(m.ID), Backend: g.profile.redact(m.Backend),
			State: g.profile.redact(string(m.State)), Workspace: g.profile.redact(m.Workspace),
			Image: g.profile.redact(m.Image), OS: g.profile.redact(m.OS),
			Arch: g.profile.redact(m.Arch), Shell: g.profile.redact(m.DefaultShell),
			Terminal: m.Terminal, Browser: m.Browser, Desktop: m.Desktop,
		}
	}
	return snapshot
}

func (g *gamAPI) readStatus(ctx context.Context) Status {
	result := InitialStatus()
	result.LocalAPI = Unavailable
	result.CheckedAt = time.Now()
	fail := func(message string) Status {
		result.CurrentError = message
		result.LastError, result.LastErrorAt = message, time.Now()
		return result
	}
	report, err := g.client.ManagementStatus(ctx)
	if err != nil {
		return fail(safeStatusError(err))
	}
	if err := client.ValidateManagementStatus(report); err != nil {
		return fail("状态接口不可用；响应格式无效")
	}
	result.Service = processState(report.ProcessRunning)
	result.LocalAPI = localAPIState(report.LocalAPI.Listening)
	result.Tunnel = connectionState(string(report.TunnelState))
	result.PID = report.PID
	result.StartedAt, result.UpdatedAt = report.StartedAt, report.UpdatedAt
	result.LocalAddress = g.profile.redact(report.LocalAPI.Address)
	return result
}

func processState(running bool) State {
	if running {
		return Running
	}
	return Stopped
}

func localAPIState(listening bool) State {
	if listening {
		return Connected
	}
	return Disconnected
}

func connectionState(state string) State {
	switch State(state) {
	case Stopped, Connected, Disconnected, Connecting, Disabled, Failed:
		return State(state)
	default:
		return Unknown
	}
}

func safeStatusError(err error) string {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		if apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden {
			return "状态接口不可用；身份验证失败"
		}
		return "状态接口不可用"
	}
	return "状态接口不可用；请求失败或超时"
}

// Do not render raw client/URL/server errors: they may contain credentials.
func safeRequestError(err error) string {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return "机器列表身份验证失败"
		case http.StatusNotFound:
			return "机器列表接口不可用"
		default:
			return "机器列表请求失败"
		}
	}
	return "机器列表不可用；请检查地址、服务与网络"
}
