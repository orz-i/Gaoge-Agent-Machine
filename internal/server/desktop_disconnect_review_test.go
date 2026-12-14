package server

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type lateDisconnectWriter struct {
	faultResponseWriter
	beforeFailure func()
}

func (w *lateDisconnectWriter) FlushError() error {
	w.beforeFailure()
	return errors.New("previous manual observer disconnected")
}

func TestStrictDesktopLateDisconnectKeepsReclaimedLease(t *testing.T) {
	f := newStrictFixture(t, "shared")
	h, state := f.open(t, "shared")
	first := f.transfer(t, h, state.ID, "manual", 1, "")
	var next v1.DesktopControlResult
	w := &lateDisconnectWriter{beforeFailure: func() {
		next = f.transfer(t, h, state.ID, "manual", first.ControlEpoch, "")
	}}
	base := localDesktops + "/" + state.ID
	headers := http.Header{v1.DesktopControlTokenHeader: {first.Token}}
	f.ServeHTTP(w, desktopHTTP("GET", base+"/screenshot", nil, headers))
	if w.writes != 1 || next.ControlEpoch != 3 || first.Token == next.Token || f.driver.stopped.Load() != 2 {
		t.Fatalf("late disconnect after reclaim, epoch=%d stops=%d", next.ControlEpoch, f.driver.stopped.Load())
	}
	desktopRejectionBody(t, f.request("GET", base+"/screenshot", nil, headers), 403, "denied")
	for _, path := range []string{localDesktops, localDesktops + "?include=capabilities"} {
		list := f.request("GET", path, nil, nil)
		body := list.Body.String()
		if list.Code != 200 || !strings.Contains(body, `"controlEpoch":3`) || strings.Contains(body, first.Token) || strings.Contains(body, next.Token) {
			t.Fatal("list did not return a redacted current lease")
		}
	}
	frame, err := h.Screenshot(t.Context(), next.Token)
	if err != nil {
		t.Fatal(err)
	}
	result, err := h.Action(t.Context(), desktopType(next.Token, next.ControlEpoch, frame.ObservationID))
	if err != nil || result.ControlOwner != "manual" || f.driver.sent.Load() != 1 {
		t.Fatalf("reclaimed manual session could not act once, got %v", err)
	}
}
