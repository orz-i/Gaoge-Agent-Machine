package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var defaultPreviewPorts = []int{3000, 3001, 4173, 4200, 5000, 5173, 5174, 8000, 8080, 8888}

type previewPort struct {
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
}

func (s *Server) previewRoutes() {
	s.mux.HandleFunc("/v1/machines/{machine}/ports", s.discoverPreviewPorts)
	s.mux.HandleFunc("/v1/machines/{machine}/ports/{port}", s.previewPort)
	s.mux.HandleFunc("/v1/machines/{machine}/ports/{port}/{path...}", s.previewPort)
}

func (s *Server) discoverPreviewPorts(w http.ResponseWriter, r *http.Request) {
	m, ok := s.getTarget(w, r)
	if !ok {
		return
	}
	if m.Backend != "local" {
		respondError(w, errDisabled, nil)
		return
	}
	ports, err := requestedPreviewPorts(r.URL.Query().Get("ports"))
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_ports", err, nil)
		return
	}
	results := make(chan previewPort, len(ports))
	for _, port := range ports {
		go probePreviewPort(r.Context(), port, results)
	}
	found := make([]previewPort, 0, len(ports))
	for range ports {
		select {
		case result := <-results:
			if result.Port != 0 {
				found = append(found, result)
			}
		case <-r.Context().Done():
			jsonResponse(w, http.StatusOK, map[string][]previewPort{"ports": {}})
			return
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Port < found[j].Port })
	jsonResponse(w, http.StatusOK, map[string][]previewPort{"ports": found})
}

func requestedPreviewPorts(raw string) ([]int, error) {
	if raw == "" {
		return append([]int(nil), defaultPreviewPorts...), nil
	}
	values := strings.Split(raw, ",")
	if len(values) > 32 {
		return nil, errors.New("at most 32 preview ports may be requested")
	}
	ports := make([]int, 0, len(values))
	seen := make(map[int]struct{}, len(values))
	for _, value := range values {
		port, err := parsePreviewPort(strings.TrimSpace(value))
		if err != nil {
			return nil, errors.New("preview ports must be integers from 1024 through 65535")
		}
		if _, exists := seen[port]; exists {
			continue
		}
		seen[port] = struct{}{}
		ports = append(ports, port)
	}
	return ports, nil
}

func probePreviewPort(ctx context.Context, port int, result chan<- previewPort) {
	probeCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(probeCtx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err == nil {
		closeConnResource(conn, "preview probe")
		result <- previewPort{Port: port, Protocol: "http"}
		return
	}
	result <- previewPort{}
}

func parsePreviewPort(raw string) (int, error) {
	if !decimalDigits(raw) {
		return 0, errors.New("preview port must be an integer from 1024 through 65535")
	}
	port, err := strconv.Atoi(raw)
	if err != nil || port < 1024 || port > 65535 {
		return 0, errors.New("preview port must be an integer from 1024 through 65535")
	}
	return port, nil
}

func decimalDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, digit := range value {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

func parseTunnelPreview(raw string) (string, int, url.URL, bool, error) {
	u, err := url.ParseRequestURI(raw)
	if err != nil {
		return "", 0, url.URL{}, strings.Contains(raw, "/ports/"), err
	}
	machineID, portText, rawPath, recognized, err := parseTunnelPreviewPath(u.Path, u.EscapedPath())
	if !recognized || err != nil {
		return machineID, 0, url.URL{}, recognized, err
	}
	port, err := parsePreviewPort(portText)
	if err != nil {
		return machineID, 0, url.URL{}, true, err
	}
	if u.IsAbs() || u.Host != "" || u.User != nil || u.Fragment != "" {
		return machineID, 0, url.URL{}, true, errors.New("invalid preview WebSocket URL")
	}
	decodedPath := "/"
	if rawPath != "" {
		decodedPath, err = url.PathUnescape(rawPath)
		if err != nil {
			return machineID, 0, url.URL{}, true, errors.New("invalid preview WebSocket path")
		}
	}
	target := url.URL{Scheme: "ws", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), Path: decodedPath, RawQuery: u.RawQuery}
	if rawPath != "" {
		target.RawPath = rawPath
	}
	return machineID, port, target, true, nil
}

func parseTunnelPreviewPath(path, escapedPath string) (string, string, string, bool, error) {
	rest, ok := strings.CutPrefix(path, "/v1/machines/")
	if !ok {
		return "", "", "", false, nil
	}
	machineID, rest, ok := strings.Cut(rest, "/")
	if !ok {
		return "", "", "", false, nil
	}
	rest, ok = strings.CutPrefix(rest, "ports/")
	if !ok {
		return "", "", "", false, nil
	}
	portText, _, _ := strings.Cut(rest, "/")
	if machineID != "local" && !localRootID.MatchString(machineID) && !resourceID.MatchString(machineID) {
		return machineID, portText, "", true, errors.New("invalid preview machine ID")
	}
	prefix := "/v1/machines/" + machineID + "/ports/" + portText
	if escapedPath != prefix && !strings.HasPrefix(escapedPath, prefix+"/") {
		return machineID, portText, "", true, errors.New("invalid preview WebSocket path")
	}
	return machineID, portText, strings.TrimPrefix(escapedPath, prefix), true, nil
}

func (s *Server) previewPort(w http.ResponseWriter, r *http.Request) {
	port, err := parsePreviewPort(r.PathValue("port"))
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_port", err, nil)
		return
	}
	m, ok := s.getTarget(w, r)
	if !ok {
		return
	}
	if m.Backend != "local" {
		respondError(w, errDisabled, nil)
		return
	}
	if websocket.IsWebSocketUpgrade(r) {
		s.proxyPreviewWebSocket(w, r, port)
		return
	}
	s.proxyPreviewHTTP(w, r, port)
}

func previewRelativePath(r *http.Request) (string, string, error) {
	base := "/v1/machines/" + r.PathValue("machine") + "/ports/" + r.PathValue("port")
	escaped := r.URL.EscapedPath()
	if escaped != base && !strings.HasPrefix(escaped, base+"/") {
		return "", "", errors.New("invalid preview path")
	}
	relative := strings.TrimPrefix(escaped, base)
	if relative == "" {
		return "/", "", nil
	}
	decoded, err := url.PathUnescape(relative)
	if err != nil {
		return "", "", errors.New("invalid preview path")
	}
	return decoded, relative, nil
}

func (s *Server) proxyPreviewHTTP(w http.ResponseWriter, r *http.Request, port int) {
	requestPath, rawPath, err := previewRelativePath(r)
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_path", err, nil)
		return
	}
	proxy := &httputil.ReverseProxy{
		Transport: previewHTTPTransport,
		Rewrite: func(request *httputil.ProxyRequest) {
			request.Out.URL.Scheme = "http"
			request.Out.URL.Host = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
			request.Out.URL.Path = requestPath
			request.Out.URL.RawPath = rawPath
			request.Out.Host = request.Out.URL.Host
		},
		ModifyResponse: stripPreviewFrameRestrictions,
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "preview upstream unavailable", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
}

var previewHTTPTransport = &http.Transport{
	Proxy:       nil,
	DialContext: strictLoopbackDial,
}

func strictLoopbackDial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" {
		return nil, errors.New("preview dial target must be 127.0.0.1")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1024 || portNumber > 65535 {
		return nil, errors.New("preview dial port is invalid")
	}
	return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
}

func stripPreviewFrameRestrictions(response *http.Response) error {
	response.Header.Del("X-Frame-Options")
	policies := response.Header.Values("Content-Security-Policy")
	response.Header.Del("Content-Security-Policy")
	for _, policy := range policies {
		if sanitized := removeFrameAncestors(policy); sanitized != "" {
			response.Header.Add("Content-Security-Policy", sanitized)
		}
	}
	return nil
}

func removeFrameAncestors(policy string) string {
	directives := strings.Split(policy, ";")
	kept := make([]string, 0, len(directives))
	for _, directive := range directives {
		trimmed := strings.TrimSpace(directive)
		fields := strings.Fields(trimmed)
		if (len(fields) == 0 || !strings.EqualFold(fields[0], "frame-ancestors")) && trimmed != "" {
			kept = append(kept, trimmed)
		}
	}
	return strings.Join(kept, "; ")
}

func (s *Server) proxyPreviewWebSocket(w http.ResponseWriter, r *http.Request, port int) {
	requestPath, rawPath, err := previewRelativePath(r)
	if err != nil {
		fail(w, http.StatusBadRequest, "invalid_path", err, nil)
		return
	}
	target := url.URL{Scheme: "ws", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), Path: requestPath, RawPath: rawPath, RawQuery: r.URL.RawQuery}
	upstream, err := dialPreviewWebSocket(r.Context(), target, r.Header)
	if err != nil {
		http.Error(w, "preview upstream unavailable", http.StatusBadGateway)
		return
	}
	downstream, err := sameOriginUpgrader.Upgrade(w, r, nil)
	if err != nil {
		closeConnResource(upstream, "preview upstream")
		return
	}
	relayWebSockets(r.Context(), downstream, upstream)
}

func dialPreviewWebSocket(ctx context.Context, target url.URL, headers http.Header) (*websocket.Conn, error) {
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second, NetDialContext: strictLoopbackDial}
	upstream, response, err := dialer.DialContext(ctx, target.String(), previewWebSocketHeaders(headers))
	if response != nil && response.Body != nil {
		err = errors.Join(err, response.Body.Close())
	}
	if err != nil && upstream != nil {
		closeConnResource(upstream, "failed preview upstream")
		return nil, err
	}
	return upstream, err
}

func previewWebSocketHeaders(source http.Header) http.Header {
	filtered := make(http.Header)
	for _, key := range []string{"Cookie", "Origin"} {
		for _, value := range source.Values(key) {
			filtered.Add(key, value)
		}
	}
	return filtered
}

func relayWebSockets(ctx context.Context, first, second websocketRelayConn) {
	closeBoth := sync.OnceFunc(func() {
		closeConnResource(first, "preview WebSocket relay")
		closeConnResource(second, "preview WebSocket relay")
	})
	stopClose := context.AfterFunc(ctx, closeBoth)
	defer stopClose()
	results := make(chan error, 2)
	go relayWebSocketDirection(first, second, results)
	go relayWebSocketDirection(second, first, results)
	<-results
	closeBoth()
	<-results
}

func relayWebSocketDirection(source, destination websocketRelayConn, results chan<- error) {
	for {
		kind, data, err := source.ReadMessage()
		if err != nil {
			results <- err
			return
		}
		if kind != websocket.TextMessage && kind != websocket.BinaryMessage {
			results <- fmt.Errorf("unsupported WebSocket message type %d", kind)
			return
		}
		if err := destination.WriteMessage(kind, data); err != nil {
			results <- err
			return
		}
	}
}
