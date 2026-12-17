// Package client consumes the versioned GAM Machine HTTP API.
package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Receipts can include 16 commands with two 16 KiB streams each. JSON escaping
// can expand those streams sixfold, including in error responses and SSE.
const maxJSONResponseBytes = 16 << 20

type Client struct {
	base      string
	token     string
	http      *http.Client
	tlsConfig *tls.Config
}

type APIError struct {
	Status int
	Detail v1.Error
}

func (e *APIError) Error() string {
	return fmt.Sprintf("GAM HTTP %d %s: %s", e.Status, e.Detail.Code, e.Detail.Message)
}

func New(base, token string) (*Client, error) {
	u, err := parseEndpoint(base)
	if err != nil {
		return nil, err
	}
	if token == "" || strings.ContainsAny(token, " \r\n\t") {
		return nil, errors.New("bearer token required")
	}
	defaultTransport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, errors.New("default HTTP transport must be *http.Transport")
	}
	transport := defaultTransport.Clone()
	transport.Proxy = nil
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &Client{base: strings.TrimSuffix(u.String(), "/"), token: token, http: &http.Client{
		Transport: transport, CheckRedirect: refuseRedirect,
	}}, nil
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func parseEndpoint(base string) (*url.URL, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || u.RawPath != "" {
		return nil, errors.New("GAM endpoint must be a base HTTP(S) URL")
	}
	if u.Scheme != "https" {
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "http" || ip == nil || !ip.IsLoopback() {
			return nil, errors.New("plain HTTP is allowed only for loopback")
		}
	}
	return u, nil
}

func (c *Client) Close() { c.http.CloseIdleConnections() }

func (c *Client) newRequest(ctx context.Context, method, path, contentType string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+v1.Prefix+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return req, nil
}

func (c *Client) request(ctx context.Context, method, path, contentType string, body io.Reader) (*http.Response, error) {
	req, err := c.newRequest(ctx, method, path, contentType, body)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close() //nolint:errcheck // The API error takes precedence over closing its response body.
		e := &APIError{Status: resp.StatusCode}
		if err = json.NewDecoder(io.LimitReader(resp.Body, maxJSONResponseBytes)).Decode(&e.Detail); err != nil {
			e.Detail.Code = "http_error"
			e.Detail.Message = resp.Status
		}
		return nil, e
	}
	return resp, nil
}

func (c *Client) json(ctx context.Context, method, path string, body, result any) (err error) {
	var src io.Reader
	ctype := ""
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		src = bytes.NewReader(b)
		ctype = "application/json"
	}
	resp, err := c.request(ctx, method, path, ctype, src)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	if result == nil {
		_, err = io.Copy(io.Discard, resp.Body)
		return err
	}
	r := io.LimitReader(resp.Body, maxJSONResponseBytes)
	if chunk, ok := result.(*v1.OutputChunk); ok {
		return decodeOutput(r, chunk)
	}
	return json.NewDecoder(r).Decode(result)
}

func segment(s string) string                  { return url.PathEscape(s) }
func mp(id string) string                      { return "/machines/" + segment(id) }
func op(mid, id string) string                 { return mp(mid) + "/operations/" + segment(id) }
func qp(path string, values url.Values) string { return path + "?" + values.Encode() }
func filePath(id, path string) string          { return qp(mp(id)+"/file", url.Values{"path": {path}}) }

func (c *Client) ListMachines(ctx context.Context) ([]v1.Machine, error) {
	var r []v1.Machine
	err := c.json(ctx, "GET", "/machines", nil, &r)
	return r, err
}

// ManagementStatus returns the authenticated local connect runtime status.
func (c *Client) ManagementStatus(ctx context.Context) (status v1.ConnectStatus, err error) {
	resp, err := c.request(ctx, "GET", "/management/status", "", nil)
	if err != nil {
		return v1.ConnectStatus{}, err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	const maxStatusBytes = 16 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxStatusBytes+1))
	if err != nil || len(body) > maxStatusBytes {
		return v1.ConnectStatus{}, errors.New("invalid management status")
	}
	return decodeManagementStatus(body)
}

func decodeManagementStatus(body []byte) (v1.ConnectStatus, error) {
	var wire struct {
		Version        *int    `json:"version"`
		InstanceID     *string `json:"instance_id"`
		PID            *int    `json:"pid"`
		ProcessRunning *bool   `json:"process_running"`
		LocalAPI       *struct {
			Listening *bool           `json:"listening"`
			Address   json.RawMessage `json:"address"`
		} `json:"local_api"`
		TunnelState *v1.TunnelState `json:"tunnel_state"`
		StartedAt   *time.Time      `json:"started_at"`
		UpdatedAt   *time.Time      `json:"updated_at"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	// Versioned responses may grow additive fields. Presence and types of
	// known required fields are still checked below.
	if err := decoder.Decode(&wire); err != nil {
		return v1.ConnectStatus{}, errors.New("invalid management status")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return v1.ConnectStatus{}, errors.New("invalid management status")
	}
	if wire.Version == nil || wire.InstanceID == nil || wire.PID == nil || wire.ProcessRunning == nil || wire.LocalAPI == nil || wire.LocalAPI.Listening == nil || wire.TunnelState == nil || wire.StartedAt == nil || wire.UpdatedAt == nil {
		return v1.ConnectStatus{}, errors.New("invalid management status")
	}
	address, err := decodeManagementAddress(wire.LocalAPI.Address)
	if err != nil {
		return v1.ConnectStatus{}, err
	}
	return v1.ConnectStatus{
		Version: *wire.Version, InstanceID: *wire.InstanceID, PID: *wire.PID,
		ProcessRunning: *wire.ProcessRunning,
		LocalAPI:       v1.LocalAPIStatus{Listening: *wire.LocalAPI.Listening, Address: address},
		TunnelState:    *wire.TunnelState, StartedAt: *wire.StartedAt, UpdatedAt: *wire.UpdatedAt,
	}, nil
}

func decodeManagementAddress(raw json.RawMessage) (string, error) {
	var address string
	if len(raw) != 0 {
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &address) != nil {
			return "", errors.New("invalid management status")
		}
	}
	return address, nil
}

func (c *Client) CreateMachine(ctx context.Context, req v1.CreateMachine) (v1.Machine, error) {
	var r v1.Machine
	err := c.json(ctx, "POST", "/machines", req, &r)
	return r, err
}

func (c *Client) InspectMachine(ctx context.Context, id string) (v1.Machine, error) {
	var r v1.Machine
	err := c.json(ctx, "GET", mp(id), nil, &r)
	return r, err
}

func (c *Client) StartMachine(ctx context.Context, id string) error {
	return c.json(ctx, "POST", mp(id)+"/start", nil, nil)
}

func (c *Client) StopMachine(ctx context.Context, id string) error {
	return c.json(ctx, "POST", mp(id)+"/stop", nil, nil)
}

func (c *Client) RemoveMachine(ctx context.Context, id string) error {
	return c.json(ctx, "DELETE", mp(id), nil, nil)
}

func (c *Client) ListWorkspaces(ctx context.Context) ([]v1.Workspace, error) {
	var r []v1.Workspace
	err := c.json(ctx, "GET", "/workspaces", nil, &r)
	return r, err
}

func (c *Client) CreateWorkspace(ctx context.Context) (v1.Workspace, error) {
	var r v1.Workspace
	err := c.json(ctx, "POST", "/workspaces", nil, &r)
	return r, err
}

func (c *Client) RemoveWorkspace(ctx context.Context, id string) error {
	return c.json(ctx, "DELETE", "/workspaces/"+segment(id), nil, nil)
}

func (c *Client) ListLocalRoots(ctx context.Context) ([]v1.LocalRoot, error) {
	var r v1.ListLocalRootsResponse
	if err := c.json(ctx, "GET", "/local/roots", nil, &r); err != nil {
		return nil, err
	}
	return r.Roots, nil
}

func (c *Client) AddLocalRoot(ctx context.Context, path, name string) (v1.LocalRoot, error) {
	var r v1.LocalRoot
	err := c.json(ctx, "POST", "/local/roots", v1.AddLocalRootRequest{Path: path, Name: name}, &r)
	return r, err
}

func (c *Client) RemoveLocalRoot(ctx context.Context, id string) error {
	return c.json(ctx, "DELETE", "/local/roots/"+segment(id), nil, nil)
}

func (c *Client) List(ctx context.Context, id, path string) ([]v1.Entry, error) {
	var r []v1.Entry
	err := c.json(ctx, "GET", qp(mp(id)+"/files", url.Values{"path": {path}}), nil, &r)
	return r, err
}

func (c *Client) SearchFiles(ctx context.Context, id string, req v1.SearchFilesRequest) (v1.SearchFilesResponse, error) {
	var r v1.SearchFilesResponse
	err := c.json(ctx, "POST", mp(id)+"/files/search", req, &r)
	return r, err
}

func (c *Client) PatchFile(ctx context.Context, id string, req v1.PatchFileRequest) (v1.PatchFileResponse, error) {
	var r v1.PatchFileResponse
	err := c.json(ctx, "POST", mp(id)+"/files/patch", req, &r)
	return r, err
}

func (c *Client) MkdirAll(ctx context.Context, id, path string) error {
	return c.json(ctx, "POST", qp(mp(id)+"/directories", url.Values{"path": {path}}), nil, nil)
}

func (c *Client) RemoveFile(ctx context.Context, id, path string) error {
	return c.json(ctx, "DELETE", filePath(id, path), nil, nil)
}

func (c *Client) Upload(ctx context.Context, id, path string, src io.Reader) (n int64, err error) {
	n, _, err = c.UploadChecked(ctx, id, path, src, "")
	return n, err
}

// UploadChecked optionally requires an existing content hash and returns the
// published SHA-256. An empty ifMatchSHA256 performs an unchecked upload.
func (c *Client) UploadChecked(ctx context.Context, id, path string, src io.Reader, ifMatchSHA256 string) (n int64, sha256Hex string, err error) {
	values := url.Values{"path": {path}}
	if ifMatchSHA256 != "" {
		values.Set("if_match_sha256", ifMatchSHA256)
	}
	resp, err := c.request(ctx, "PUT", qp(mp(id)+"/file", values), "application/octet-stream", src)
	if err != nil {
		return 0, "", err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	var r v1.Transfer
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r)
	return r.Bytes, r.SHA256, err
}

func (c *Client) Download(ctx context.Context, id, path string, dst io.Writer) (n int64, err error) {
	resp, err := c.request(ctx, "GET", filePath(id, path), "", nil)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, resp.Body.Close()) }()
	n, err = io.Copy(dst, resp.Body)
	if err == nil && resp.Trailer.Get("Gam-Error") != "" {
		err = errors.New("GAM download failed after streaming began")
	}
	return n, err
}

func (c *Client) receipt(ctx context.Context, method, path string, req any) (v1.OperationReceipt, error) {
	var r v1.OperationReceipt
	err := c.json(ctx, method, path, req, &r)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Detail.Receipt != nil {
		r = *apiErr.Detail.Receipt
	}
	return r, err
}

func (c *Client) SubmitOperation(ctx context.Context, mid, id string, req v1.OperationRequest) (v1.OperationReceipt, error) {
	if _, err := v1.OperationCommands(req); err != nil {
		return v1.OperationReceipt{}, err
	}
	return c.receipt(ctx, "PUT", op(mid, id), req)
}

func (c *Client) QueryOperation(ctx context.Context, mid, id string) (v1.OperationReceipt, error) {
	return c.receipt(ctx, "GET", op(mid, id), nil)
}

func (c *Client) CancelOperation(ctx context.Context, mid, id string) (v1.OperationReceipt, error) {
	return c.receipt(ctx, "POST", op(mid, id)+"/cancel", nil)
}

func (c *Client) ReadOutput(ctx context.Context, mid, id, stream string, offset int64, limit int) (v1.OutputChunk, error) {
	var r v1.OutputChunk
	err := c.json(ctx, "GET", qp(op(mid, id)+"/output", url.Values{"stream": {stream}, "offset": {strconv.FormatInt(offset, 10)}, "limit": {strconv.Itoa(limit)}}), nil, &r)
	return r, err
}
