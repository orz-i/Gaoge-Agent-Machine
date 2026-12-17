package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
)

// ErrDesktopOutcomeUnknown means a desktop mutation may have taken effect.
// Inspect state before proceeding. Never replay the request on this error.
var ErrDesktopOutcomeUnknown = errors.New(v1.CodeOutcomeUnknown)

func desktopUnknown(cause error) error {
	return errors.Join(&APIError{Status: http.StatusServiceUnavailable, Detail: v1.Error{
		Code: v1.CodeOutcomeUnknown, Message: "desktop outcome unknown", Retry: new(false),
	}}, ErrDesktopOutcomeUnknown, cause)
}

// Use the same authentication, TLS configuration, dialer and timeouts as the
// rest of the SDK. A fresh HTTP/1 connection prevents net/http from retrying
// a reused connection or replaying a refused HTTP/2 stream, even for reads.
func (c *Client) desktopHTTP() *http.Client {
	h := *c.http
	h.CheckRedirect = refuseRedirect
	if transport, ok := h.Transport.(*http.Transport); ok {
		one := transport.Clone()
		one.DisableKeepAlives = true
		one.Protocols = new(http.Protocols)
		one.Protocols.SetHTTP1(true)
		if one.TLSClientConfig != nil {
			one.TLSClientConfig.NextProtos = []string{"http/1.1"}
		}
		h.Transport = one
	}
	return &h
}

type desktopRequest struct {
	method, path  string
	message       any
	token         string
	authorization string
	tokenHeader   string
	authHeader    string
	wantStatus    int
	png           bool
}

func (r desktopRequest) prepare(ctx context.Context, c *Client) (*http.Request, error) {
	var body io.Reader
	var contentType, digest string
	if r.message != nil {
		data, err := v1.EncodeDesktopJSON(r.message)
		if err != nil {
			return nil, err
		}
		body, contentType = bytes.NewReader(data), "application/json"
		if r.wantStatus == http.StatusCreated {
			digest = v1.DesktopContentDigest(data)
		}
	}
	req, err := c.newRequest(ctx, r.method, r.path, contentType, body)
	if err != nil {
		return nil, err
	}
	if req.URL.RequestURI() != v1.Prefix+r.path {
		return nil, errors.New("invalid desktop request path")
	}
	req.GetBody = nil
	tokenHeader := r.tokenHeader
	if tokenHeader == "" {
		tokenHeader = v1.DesktopControlTokenHeader
	}
	authHeader := r.authHeader
	if authHeader == "" {
		authHeader = desktopauth.AuthorizationHeader
	}
	for name, value := range map[string]string{
		v1.ContentDigestHeader: digest, tokenHeader: r.token,
		authHeader: r.authorization,
	} {
		if value != "" {
			req.Header.Set(name, value)
		}
	}
	return req, nil
}

func (r desktopRequest) failure(err error) error {
	if r.method == http.MethodGet {
		return err
	}
	return desktopUnknown(err)
}

func (r desktopRequest) rejection(status int, body []byte) error {
	api := &APIError{Status: status}
	if err := v1.DecodeDesktopJSON(body, &api.Detail); err != nil {
		return r.failure(fmt.Errorf("desktop HTTP %d: %w", status, err))
	}
	if strings.TrimSpace(api.Detail.Code) == "" || strings.TrimSpace(api.Detail.Message) == "" || api.Detail.Receipt != nil {
		return r.failure(errors.New("invalid desktop rejection"))
	}
	if api.Detail.Code == v1.CodeOutcomeUnknown {
		return errors.Join(api, ErrDesktopOutcomeUnknown)
	}
	// Only an explicit, validated negative receipt is evidence of non-delivery.
	_, action := r.message.(v1.DesktopStrictAction)
	_, mobileAction := r.message.(v1.MobileStrictAction)
	if (action || mobileAction || status == http.StatusRequestTimeout || status >= 500) && api.Detail.Delivery != v1.DesktopDeliveryNotDelivered {
		return r.failure(api)
	}
	if api.Detail.Code == v1.CodeCapabilityUnavailable {
		return errors.Join(api, v1.ErrCapabilityUnavailable)
	}
	return api
}

func (r desktopRequest) checkResponse(resp *http.Response, data []byte, media string) error {
	if resp.StatusCode != r.wantStatus && (resp.StatusCode < 400 || resp.StatusCode > 599) {
		return r.failure(fmt.Errorf("unexpected desktop HTTP %d", resp.StatusCode))
	}
	if resp.StatusCode == http.StatusNoContent {
		if len(data) != 0 {
			return r.failure(errors.New("unexpected desktop close response body"))
		}
		return nil
	}
	typ, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || typ != media || len(resp.Header.Values("Content-Type")) != 1 {
		return r.failure(fmt.Errorf("expected desktop %s response", media))
	}
	if resp.StatusCode != r.wantStatus {
		return r.rejection(resp.StatusCode, data)
	}
	return nil
}

// Consume the whole response and check for late errors before decoding even
// apparently complete JSON. A truncated error must not prove non-delivery.
func (c *Client) exchangeDesktop(ctx context.Context, r desktopRequest) ([]byte, http.Header, error) {
	req, err := r.prepare(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	resp, err := c.desktopHTTP().Do(req)
	if err != nil {
		return nil, nil, r.failure(err)
	}
	limit, media := int64(maxJSONResponseBytes), "application/json"
	if resp.StatusCode == r.wantStatus && r.png {
		limit, media = v1.MaxScreenshotBytes, "image/png"
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err = errors.Join(err, resp.Body.Close()); err != nil {
		return nil, nil, r.failure(err)
	}
	if resp.ContentLength > 0 && int64(len(data)) != resp.ContentLength {
		return nil, nil, r.failure(io.ErrUnexpectedEOF)
	}
	if int64(len(data)) > limit || len(resp.Trailer) != 0 || len(resp.Header.Values("Gam-Error")) != 0 {
		return nil, nil, r.failure(errors.New("invalid or oversized desktop response"))
	}
	return data, resp.Header, r.checkResponse(resp, data, media)
}

func (c *Client) postDesktop(ctx context.Context, path string, message any, authorization string, status int, result any) error {
	data, _, err := c.exchangeDesktop(ctx, desktopRequest{
		method: http.MethodPost, path: path, message: message, authorization: authorization, wantStatus: status,
	})
	if err != nil {
		return err
	}
	if err := v1.DecodeDesktopJSON(data, result); err != nil {
		return desktopUnknown(err)
	}
	return nil
}
