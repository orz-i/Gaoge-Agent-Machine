package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestDesktopStatusClassification(t *testing.T) {
	for _, test := range []struct {
		name, code string
		err        error
		status     int
	}{
		{"unknown outcome", v1.CodeOutcomeUnknown, machine.ErrDesktopFrozen, http.StatusServiceUnavailable},
		{"request size", "too_large", &http.MaxBytesError{Limit: 1}, http.StatusRequestEntityTooLarge},
		{"invalid request", "invalid_request", errDesktopRequest, http.StatusBadRequest},
		{"denied", "denied", errDenied, http.StatusForbidden},
		{"capability unavailable", v1.CodeCapabilityUnavailable, v1.ErrCapabilityUnavailable, http.StatusConflict},
		{"capture permission", "screen_recording_permission_required", machine.ErrDesktopCapturePermissionRequired, http.StatusForbidden},
		{"missing resource", "not_found", os.ErrNotExist, http.StatusNotFound},
		{"conflict", "conflict", machine.ErrConflict, http.StatusConflict},
		{"timeout", "timeout", context.Canceled, http.StatusGatewayTimeout},
		{"unknown operation", "operation_failed", errors.New("private backend detail"), http.StatusUnprocessableEntity},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, code := desktopStatus(test.err)
			if status != test.status || code != test.code {
				t.Fatalf("desktopStatus(%v) = %d %s", test.err, status, code)
			}
		})
	}
}

func TestDesktopFailureReturnsRedactedNonDelivery(t *testing.T) {
	writer := httptest.NewRecorder()
	failed := desktopFailure(writer, errors.Join(machine.ErrDesktopNotDelivered, errors.New("private backend detail")))
	var response v1.Error
	if failed || writer.Code != http.StatusBadRequest || v1.DecodeDesktopJSON(writer.Body.Bytes(), &response) != nil {
		t.Fatalf("desktop failure response: failed=%t status=%d body=%s", failed, writer.Code, writer.Body)
	}
	if response.Code != "invalid_request" || response.Message != "desktop request failed: invalid_request" ||
		response.Delivery != v1.DesktopDeliveryNotDelivered || response.Retry == nil || *response.Retry || strings.Contains(writer.Body.String(), "private backend detail") {
		t.Fatalf("unexpected desktop rejection: %+v", response)
	}
}

func TestDesktopResourceStatusMapsInputPermission(t *testing.T) {
	status, code := desktopResourceStatus(machine.ErrDesktopInputPermissionRequired)
	if status != http.StatusForbidden || code != "accessibility_permission_required" {
		t.Fatalf("desktopResourceStatus() = %d %s", status, code)
	}
}

func TestDesktopFailureReturnsWriteError(t *testing.T) {
	writer := &failedDesktopResponseWriter{header: make(http.Header)}
	if !desktopFailure(writer, errors.New("private backend detail")) {
		t.Fatal("desktop response write failure was not reported")
	}
	if writer.header.Get("Content-Type") != "application/json" {
		t.Fatalf("content type = %q", writer.header.Get("Content-Type"))
	}
}
