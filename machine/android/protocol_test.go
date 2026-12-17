package android

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"testing"
	"time"
)

func TestProtocolFramingRoundTripAndConcurrentStop(t *testing.T) {
	t.Parallel()
	cConn, sConn := net.Pipe()
	t.Cleanup(func() {
		closeResource(cConn)
		closeResource(sConn)
	})

	client := NewAgentClient(cConn)
	t.Cleanup(func() { closeResource(client) })

	actionReceived := make(chan uint64, 1)
	stopReceived := make(chan struct{})
	go func() {
		var heldActionID uint64
		for {
			frame, err := readFrame(sConn)
			if err != nil {
				return
			}
			id, err := headerUint64(frame.raw, "id")
			if err != nil {
				return
			}
			switch headerString(frame.header, "op") {
			case "ping":
				payload := []byte("hello-bytes")
				ignoreError(writeFrame(sConn, map[string]any{"id": id, "ok": true, "payloadBytes": len(payload)}, payload))
			case "action":
				heldActionID = id
				actionReceived <- id
			case "stop":
				close(stopReceived)
				ignoreError(writeFrame(sConn, map[string]any{"id": id, "ok": true, "released": true}, nil))
				if heldActionID != 0 {
					ignoreError(writeFrame(sConn, map[string]any{"id": heldActionID, "ok": false, "delivered": true, "errorCode": "cancelled"}, nil))
				}
			}
		}
	}()

	hdr, payload, err := client.Call(t.Context(), map[string]any{"op": "ping"})
	if err != nil {
		t.Fatalf("ping Call: %v", err)
	}
	if !headerBool(hdr, "ok") || string(payload) != "hello-bytes" {
		t.Fatalf("unexpected ping reply: hdr=%v payload=%q", hdr, payload)
	}

	actionCh, err := client.Send(map[string]any{"op": "action", "kind": "swipe"})
	if err != nil {
		t.Fatalf("Send action: %v", err)
	}
	select {
	case <-actionReceived:
	case <-time.After(time.Second):
		t.Fatal("server did not receive action")
	}

	stopHdr, _, err := client.Call(t.Context(), map[string]any{"op": "stop"})
	if err != nil {
		t.Fatalf("Call stop while action in-flight: %v", err)
	}
	if !headerBool(stopHdr, "ok") || !headerBool(stopHdr, "released") {
		t.Fatalf("unexpected stop reply: %v", stopHdr)
	}
	<-stopReceived

	select {
	case res := <-actionCh:
		if res.Err != nil || headerString(res.Header, "errorCode") != "cancelled" {
			t.Fatalf("unexpected action reply: %+v", res)
		}
	case <-time.After(time.Second):
		t.Fatal("did not receive cancelled action reply")
	}

	// Cancel context on an unanswered request and then verify Close prevents Send.
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := client.Call(cancelCtx, map[string]any{"op": "ping"}); err == nil {
		t.Fatal("expected cancelled context error")
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := client.Send(map[string]any{"op": "ping"}); err == nil {
		t.Fatal("expected Send after Close to fail")
	}
}

func TestProtocolRejectsInvalidFrames(t *testing.T) {
	t.Parallel()
	makePrefixed := func(n uint32, body []byte) *bytes.Reader {
		var buf bytes.Buffer
		var prefix [4]byte
		binary.BigEndian.PutUint32(prefix[:], n)
		buf.Write(prefix[:])
		buf.Write(body)
		return bytes.NewReader(buf.Bytes())
	}

	if _, err := readFrame(makePrefixed(0, nil)); err == nil {
		t.Fatal("expected zero header length rejected")
	}
	if _, err := readFrame(makePrefixed(maxHeaderBytes+1, nil)); err == nil {
		t.Fatal("expected oversized header rejected")
	}
	if _, err := readFrame(makePrefixed(2, []byte{0xff, 0xfe})); err == nil {
		t.Fatal("expected invalid UTF-8 rejected")
	}
	oversizedPayloadHdr := []byte(`{"id":1,"payloadBytes":16777217}`)
	if _, err := readFrame(makePrefixed(uint32(len(oversizedPayloadHdr)), oversizedPayloadHdr)); err == nil {
		t.Fatal("expected oversized payload rejected")
	}
	zeroPayloadHdr := []byte(`{"id":1,"payloadBytes":0}`)
	if _, err := readFrame(makePrefixed(uint32(len(zeroPayloadHdr)), zeroPayloadHdr)); err == nil {
		t.Fatal("expected zero payloadBytes rejected")
	}

	var out bytes.Buffer
	if err := writeFrame(&out, map[string]any{"id": 1, "payloadBytes": 5}, []byte("abc")); err == nil {
		t.Fatal("expected payload length mismatch rejected")
	}
}

func TestProtocolCheckedNormalizationAndPasswordRedaction(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		want string
	}{
		{"", ""},
		{"null", ""},
		{"true", "true"},
		{"false", ""},
		{`"true"`, "true"},
		{`" TRUE "`, "true"},
		{`"false"`, "false"},
		{`"other"`, ""},
	}
	for _, tc := range cases {
		if got := checkedText(json.RawMessage(tc.raw)); got != tc.want {
			t.Errorf("checkedText(%s) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	header := map[string]any{
		"uid":           2000,
		"activePackage": "com.example.app",
		"display":       map[string]any{"id": "0", "width": 1080, "height": 2400, "primary": true},
		"windows":       []any{map[string]any{"id": "1", "title": "App", "active": true}},
		"elements": []any{
			map[string]any{
				"ref": "e0", "windowId": "1", "role": "checkbox", "name": "Remember",
				"checked": true, "password": false,
			},
			map[string]any{
				"ref": "e1", "windowId": "1", "role": "textbox", "name": "Password",
				"value": "s3cr3t", "contentDesc": "Enter secret", "automationId": "id/pw",
				"checked": false, "password": true,
			},
		},
	}
	snap, err := decodeBindingState(header)
	if err != nil {
		t.Fatalf("decodeBindingState: %v", err)
	}
	if len(snap.Elements) != 2 || snap.Elements[0].Checked != "true" || snap.Elements[1].Checked != "" {
		t.Fatalf("unexpected checked normalization: %+v", snap.Elements)
	}
	pw := snap.Elements[1]
	if pw.Value != "" || pw.Name != "" || pw.ContentDesc != "" || pw.AutomationID != "id/pw" {
		t.Fatalf("password redaction failed: %+v", pw)
	}
}
