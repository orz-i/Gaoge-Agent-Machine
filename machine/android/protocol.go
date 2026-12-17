package android

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const (
	maxHeaderBytes  = 4 << 20
	maxPayloadBytes = 16 << 20
)

type protocolFrame struct {
	header  map[string]any
	raw     map[string]json.RawMessage
	payload []byte
}

func readFrame(reader io.Reader) (protocolFrame, error) {
	var lengthBytes [4]byte
	if _, err := io.ReadFull(reader, lengthBytes[:]); err != nil {
		return protocolFrame{}, err
	}
	headerLength := binary.BigEndian.Uint32(lengthBytes[:])
	if headerLength < 1 || headerLength > maxHeaderBytes {
		return protocolFrame{}, errors.New("invalid Android agent header length")
	}
	headerBytes := make([]byte, headerLength)
	if _, err := io.ReadFull(reader, headerBytes); err != nil {
		return protocolFrame{}, err
	}
	if !utf8.Valid(headerBytes) {
		return protocolFrame{}, errors.New("android agent header is not valid UTF-8")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(headerBytes, &raw); err != nil || raw == nil {
		return protocolFrame{}, errors.New("invalid Android agent JSON header")
	}
	var header map[string]any
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return protocolFrame{}, errors.New("invalid Android agent JSON header")
	}
	payloadLength, err := framePayloadLength(raw)
	if err != nil {
		return protocolFrame{}, err
	}
	payload := make([]byte, payloadLength)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return protocolFrame{}, err
	}
	return protocolFrame{header: header, raw: raw, payload: payload}, nil
}

func framePayloadLength(header map[string]json.RawMessage) (int, error) {
	value, ok := header["payloadBytes"]
	if !ok {
		return 0, nil
	}
	var length int64
	if err := json.Unmarshal(value, &length); err != nil || length <= 0 || length > maxPayloadBytes {
		return 0, errors.New("invalid Android agent payload length")
	}
	return int(length), nil
}

func writeFrame(writer io.Writer, header map[string]any, payload []byte) error {
	if len(payload) > maxPayloadBytes {
		return errors.New("android agent payload too large")
	}
	declared, err := declaredPayload(header)
	if err != nil {
		return err
	}
	if declared != len(payload) {
		return errors.New("android agent payload length mismatch")
	}
	headerBytes, err := json.Marshal(header)
	if err != nil {
		return err
	}
	if len(headerBytes) == 0 || len(headerBytes) > maxHeaderBytes || !utf8.Valid(headerBytes) {
		return errors.New("invalid Android agent encoded header")
	}
	var prefix [4]byte
	binary.BigEndian.PutUint32(prefix[:], uint32(len(headerBytes)))
	if _, err := writer.Write(prefix[:]); err != nil {
		return err
	}
	if _, err := writer.Write(headerBytes); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := writer.Write(payload); err != nil {
			return err
		}
	}
	if flusher, ok := writer.(interface{ Flush() error }); ok {
		if err := flusher.Flush(); err != nil {
			return err
		}
	}
	return nil
}

func declaredPayload(header map[string]any) (int, error) {
	value, ok := header["payloadBytes"]
	if !ok {
		return 0, nil
	}
	switch number := value.(type) {
	case int:
		return validPayloadLength(int64(number))
	case int64:
		return validPayloadLength(number)
	case uint64:
		if number <= maxPayloadBytes {
			return validPayloadLength(int64(number))
		}
	case float64:
		if number == float64(int(number)) {
			return validPayloadLength(int64(number))
		}
	}
	return 0, errors.New("invalid Android agent payload length")
}

func validPayloadLength(length int64) (int, error) {
	if length <= 0 || length > maxPayloadBytes {
		return 0, errors.New("invalid Android agent payload length")
	}
	return int(length), nil
}

type AgentResponse struct {
	Header  map[string]any
	Payload []byte
	Err     error
}

type AgentClient struct {
	conn    net.Conn
	writeMu sync.Mutex
	mu      sync.Mutex
	closed  bool
	pending map[uint64]chan AgentResponse
	nextID  atomic.Uint64
	done    chan struct{}
	once    sync.Once
	lastErr error
}

func NewAgentClient(conn net.Conn) *AgentClient {
	return newProtocol(conn)
}

func newProtocol(conn net.Conn) *AgentClient {
	client := &AgentClient{conn: conn, pending: make(map[uint64]chan AgentResponse), done: make(chan struct{})}
	go client.readLoop()
	return client
}

func (c *AgentClient) Done() <-chan struct{} { return c.done }

func (c *AgentClient) Error() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

func (c *AgentClient) readLoop() {
	for {
		frame, err := readFrame(c.conn)
		if err != nil {
			c.fail(err)
			return
		}
		id, err := headerUint64(frame.raw, "id")
		if err != nil {
			c.fail(err)
			return
		}
		c.mu.Lock()
		response := c.pending[id]
		if response != nil {
			delete(c.pending, id)
		}
		c.mu.Unlock()
		if response != nil {
			response <- AgentResponse{Header: frame.header, Payload: frame.payload}
		}
	}
}

func (c *AgentClient) fail(err error) {
	c.once.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.lastErr = err
		pending := c.pending
		c.pending = make(map[uint64]chan AgentResponse)
		c.mu.Unlock()
		close(c.done)
		for _, response := range pending {
			response <- AgentResponse{Err: err}
		}
	})
}

func (c *AgentClient) Close() error {
	if c.conn == nil {
		c.fail(io.ErrClosedPipe)
		return nil
	}
	err := c.conn.Close()
	c.fail(io.ErrClosedPipe)
	return err
}

func (c *AgentClient) Send(request map[string]any) (<-chan AgentResponse, error) {
	return c.SendContext(context.Background(), request)
}

func (c *AgentClient) SendContext(ctx context.Context, request map[string]any) (<-chan AgentResponse, error) {
	_, response, err := c.sendContext(ctx, request)
	return response, err
}

func (c *AgentClient) sendContext(ctx context.Context, request map[string]any) (uint64, <-chan AgentResponse, error) {
	if ctx == nil {
		return 0, nil, errors.New("nil protocol context")
	}
	if err := ctx.Err(); err != nil {
		return 0, nil, err
	}
	select {
	case <-c.done:
		return 0, nil, c.closedError()
	default:
	}
	id := c.nextID.Add(1)
	header := make(map[string]any, len(request)+1)
	for key, value := range request {
		header[key] = value
	}
	header["id"] = id
	response := make(chan AgentResponse, 1)
	c.mu.Lock()
	if c.closed {
		err := c.lastErr
		c.mu.Unlock()
		if err == nil {
			err = io.ErrClosedPipe
		}
		return 0, nil, err
	}
	c.pending[id] = response
	c.mu.Unlock()
	c.writeMu.Lock()
	err := writeFrame(c.conn, header, nil)
	c.writeMu.Unlock()
	if err != nil {
		c.removePending(id)
		c.fail(err)
		return 0, nil, err
	}
	return id, response, nil
}

func (c *AgentClient) Call(ctx context.Context, request map[string]any) (map[string]any, []byte, error) {
	id, response, err := c.sendContext(ctx, request)
	if err != nil {
		return nil, nil, err
	}
	select {
	case result := <-response:
		return result.Header, result.Payload, result.Err
	case <-ctx.Done():
		c.removePending(id)
		return nil, nil, ctx.Err()
	case <-c.done:
		return nil, nil, c.closedError()
	}
}

func (c *AgentClient) removePending(id uint64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *AgentClient) closedError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastErr != nil {
		return c.lastErr
	}
	return io.ErrClosedPipe
}

func headerUint64(raw map[string]json.RawMessage, key string) (uint64, error) {
	value, ok := raw[key]
	if !ok {
		return 0, fmt.Errorf("android agent response missing %s", key)
	}
	var number uint64
	if err := json.Unmarshal(value, &number); err != nil {
		return 0, fmt.Errorf("invalid android agent %s: %w", key, err)
	}
	return number, nil
}

func headerString(header map[string]any, key string) string {
	value, ok := header[key].(string)
	if !ok {
		return ""
	}
	return value
}

func headerBool(header map[string]any, key string) bool {
	value, ok := header[key].(bool)
	if !ok {
		return false
	}
	return value
}

func headerInt(header map[string]any, key string) int {
	value, ok := header[key].(float64)
	if !ok || value != float64(int(value)) {
		return 0
	}
	return int(value)
}

type agentDisplay struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Primary     bool    `json:"primary"`
	Width       int     `json:"width"`
	Height      int     `json:"height"`
	Rotation    int     `json:"rotation"`
	DPI         int     `json:"dpi"`
	ScaleFactor float64 `json:"scaleFactor"`
}

type agentWindow struct {
	ID           string         `json:"id"`
	Title        string         `json:"title"`
	PackageName  string         `json:"packageName"`
	ActivityName string         `json:"activityName"`
	DisplayID    string         `json:"displayId"`
	Layer        int            `json:"layer"`
	Active       bool           `json:"active"`
	Focused      bool           `json:"focused"`
	Bounds       v1.DesktopRect `json:"bounds"`
}

type agentElement struct {
	Ref          string          `json:"ref"`
	ParentRef    string          `json:"parentRef"`
	WindowID     string          `json:"windowId"`
	Role         string          `json:"role"`
	PlatformRole string          `json:"platformRole"`
	Name         string          `json:"name"`
	AutomationID string          `json:"automationId"`
	Value        string          `json:"value"`
	ContentDesc  string          `json:"contentDesc"`
	Enabled      bool            `json:"enabled"`
	Focused      bool            `json:"focused"`
	Selected     bool            `json:"selected"`
	Checked      json.RawMessage `json:"checked"`
	Expanded     *bool           `json:"expanded"`
	Offscreen    bool            `json:"offscreen"`
	ReadOnly     bool            `json:"readOnly"`
	Password     bool            `json:"password"`
	Actions      []string        `json:"actions"`
	Bounds       v1.DesktopRect  `json:"bounds"`
	FrameBounds  *v1.DesktopRect `json:"frameBounds"`
	NormBounds   *v1.DesktopRect `json:"normBounds"`
	Depth        int             `json:"depth"`
}

type agentEnvelope struct {
	UID           int            `json:"uid"`
	Locked        bool           `json:"locked"`
	Secure        bool           `json:"secure"`
	ActivePackage string         `json:"activePackage"`
	View          string         `json:"view"`
	Display       agentDisplay   `json:"display"`
	Windows       []agentWindow  `json:"windows"`
	Elements      []agentElement `json:"elements"`
	ElementsTrunc bool           `json:"elementsTruncated"`
}

func decodeEnvelope(header map[string]any) (agentEnvelope, error) {
	data, err := json.Marshal(header)
	if err != nil {
		return agentEnvelope{}, err
	}
	var envelope agentEnvelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		return agentEnvelope{}, err
	}
	if envelope.Windows == nil {
		envelope.Windows = []agentWindow{}
	}
	return envelope, nil
}

func decodeBindingState(header map[string]any) (v1.MobileSnapshot, error) {
	envelope, err := decodeEnvelope(header)
	if err != nil {
		return v1.MobileSnapshot{}, err
	}
	return envelopeSnapshot(envelope), nil
}

func envelopeSnapshot(envelope agentEnvelope) v1.MobileSnapshot {
	snapshot := v1.MobileSnapshot{
		DisplayID: envelope.Display.ID, Width: envelope.Display.Width, Height: envelope.Display.Height,
		Rotation: envelope.Display.Rotation, Locked: envelope.Locked, Secure: envelope.Secure,
		ActivePackage: envelope.ActivePackage, Displays: []v1.MobileDisplay{mobileDisplay(envelope.Display)},
		Windows: make([]v1.MobileWindow, 0, len(envelope.Windows)),
	}
	for _, window := range envelope.Windows {
		snapshot.Windows = append(snapshot.Windows, v1.MobileWindow{
			ID: window.ID, Title: window.Title, PackageName: window.PackageName, ActivityName: window.ActivityName,
			DisplayID: window.DisplayID, Layer: window.Layer, Active: window.Active, Focused: window.Focused, Bounds: window.Bounds,
		})
		if window.Active && snapshot.ActiveWindow == nil {
			active := snapshot.Windows[len(snapshot.Windows)-1]
			snapshot.ActiveWindow = &active
		}
	}
	for _, element := range envelope.Elements {
		public := v1.MobileUIElement{DesktopUIElement: v1.DesktopUIElement{
			Ref: element.Ref, ParentRef: element.ParentRef, WindowID: element.WindowID, Role: element.Role,
			PlatformRole: element.PlatformRole, Name: element.Name, AutomationID: element.AutomationID, Value: element.Value,
			Enabled: element.Enabled, Focused: element.Focused, Selected: element.Selected, Checked: checkedText(element.Checked),
			Expanded: element.Expanded, Offscreen: element.Offscreen, ReadOnly: element.ReadOnly, Password: element.Password,
			Actions: slices.Clone(element.Actions), Bounds: element.Bounds, FrameBounds: element.FrameBounds, NormBounds: element.NormBounds,
			Depth: element.Depth,
		}, ContentDesc: element.ContentDesc}
		if public.Password {
			public.Value, public.Name, public.ContentDesc = "", "", ""
		}
		snapshot.Elements = append(snapshot.Elements, public)
	}
	snapshot.ElementsTruncated = envelope.ElementsTrunc
	if snapshot.Elements == nil {
		snapshot.Elements = []v1.MobileUIElement{}
	}
	return snapshot
}

func mobileDisplay(display agentDisplay) v1.MobileDisplay {
	return v1.MobileDisplay{ID: display.ID, Name: display.Name, Primary: display.Primary, Width: display.Width, Height: display.Height, Rotation: display.Rotation, DPI: display.DPI, ScaleFactor: display.ScaleFactor}
}

func checkedText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var boolean bool
	if json.Unmarshal(raw, &boolean) == nil {
		if boolean {
			return "true"
		}
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "true":
			return "true"
		case "false":
			return "false"
		}
	}
	return ""
}
