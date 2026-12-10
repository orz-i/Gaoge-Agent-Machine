package app

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/desktop/internal/management"
)

// API never starts GAM, handles tunnel credentials or implements host behavior.
type API interface {
	Read(context.Context) Snapshot
	OpenTerminal(context.Context, string, int, int) (*TerminalConn, error)
	Close()
}

type gamAPI struct {
	profile Profile
	client  *client.Client
	status  *http.Client
}

func NewGAM(profile Profile) (API, error) {
	// Profiles can only be constructed through NewProfile, but reject the zero
	// value here as well. client.New enforces the shared client endpoint policy.
	c, err := client.New(profile.info.Endpoint, profile.token)
	if err != nil {
		return nil, errors.New("无法创建 GAM 客户端，请检查连接设置")
	}
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		c.Close()
		return nil, errors.New("无法创建 GAM HTTP 传输")
	}
	tr := transport.Clone()
	tr.Proxy = nil
	tr.ResponseHeaderTimeout = 5 * time.Second
	return &gamAPI{profile: profile, client: c, status: &http.Client{
		Transport: tr,
		Timeout:   8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

func (g *gamAPI) Close() {
	g.client.Close()
	g.status.CloseIdleConnections()
}

func (g *gamAPI) OpenTerminal(ctx context.Context, id string, cols, rows int) (*TerminalConn, error) {
	return OpenTerminal(ctx, g.client, id, cols, rows)
}

func (g *gamAPI) Read(ctx context.Context) Snapshot {
	snapshot := Snapshot{Status: g.readStatus(ctx)}
	machines, err := g.client.ListMachines(ctx)
	if err != nil {
		snapshot.MachineError = safeRequestError(err)
		if snapshot.Status.LastError == "" {
			snapshot.Status.LastError = snapshot.MachineError
			snapshot.Status.LastErrorAt = time.Now()
		}
		return snapshot
	}
	snapshot.MachinesAt = time.Now()
	for _, m := range machines {
		snapshot.Machines = append(snapshot.Machines, Machine{
			ID: g.profile.redact(m.ID), Backend: g.profile.redact(m.Backend),
			State: g.profile.redact(string(m.State)), Workspace: g.profile.redact(m.Workspace),
			Image: g.profile.redact(m.Image), OS: g.profile.redact(m.OS),
			Arch: g.profile.redact(m.Arch), Shell: g.profile.redact(m.DefaultShell),
			Terminal: m.Terminal, Browser: m.Browser, Desktop: m.Desktop,
		})
	}
	return snapshot
}

func (g *gamAPI) readStatus(ctx context.Context) Status {
	result := InitialStatus()
	result.LocalAPI = Unavailable
	result.CheckedAt = time.Now()
	fail := func(message string) Status {
		result.LastError, result.LastErrorAt = message, time.Now()
		return result
	}
	// There is no management/status method in the shared client in this
	// checkout. Keep this temporary authenticated transport isolated here;
	// replace it with that method when the backend/client contract lands.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.profile.info.Endpoint+management.StatusPath, nil)
	if err != nil {
		return fail("状态接口不可用")
	}
	req.Header.Set("Authorization", "Bearer "+g.profile.token)
	req.Header.Set("Accept", "application/json")
	resp, err := g.status.Do(req)
	if err != nil {
		return fail("状态接口不可用；请求失败或超时")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fail("状态接口不可用；身份验证失败")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fail("状态接口不可用")
	}
	report, err := management.Decode(resp.Body)
	if err != nil {
		return fail("状态接口不可用；响应格式尚不支持")
	}
	result.Service = serviceState(report.Process)
	result.LocalAPI = connectionState(report.LocalAPI)
	result.Tunnel = connectionState(report.Tunnel)
	if report.HasError {
		result.LastError = "管理服务报告错误（详细信息请在服务端查看）"
		result.LastErrorAt = report.LastErrorAt
		if result.LastErrorAt.IsZero() {
			result.LastErrorAt = time.Now()
		}
	}
	return result
}

func serviceState(state string) State {
	switch State(state) {
	case Running, Stopped, Starting, Failed:
		return State(state)
	default:
		return Unknown
	}
}

func connectionState(state string) State {
	switch State(state) {
	case Connected, Disconnected, Connecting, Disabled, Failed:
		return State(state)
	default:
		return Unknown
	}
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
