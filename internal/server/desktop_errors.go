package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type desktopRejection struct {
	cause  error
	status int
	code   string
}

var desktopErrors = []desktopRejection{
	{machine.ErrDesktopCapturePermissionRequired, 403, "screen_recording_permission_required"},
	{machine.ErrDesktopInputPermissionRequired, 403, "accessibility_permission_required"},
	{machine.ErrDesktopElementNotFound, 404, "element_not_found"},
	{machine.ErrDesktopElementStale, 409, v1.CodeElementStale},
	{machine.ErrDesktopActionUnsupported, 409, v1.CodeActionUnsupported},
	{machine.ErrDesktopAccessibilityUnavailable, 501, "accessibility_unavailable"},
	{machine.ErrDesktopLocked, 409, v1.CodeDesktopLocked},
	{machine.ErrDesktopInputBlocked, 409, "uipi_blocked"},
	{machine.ErrDesktopHotkeyBlocked, 403, "hotkey_blocked"},
	{machine.ErrHostDesktopUnsupported, 403, "disabled"},
}

func desktopError(err error) (int, string) {
	for _, e := range desktopErrors {
		if errors.Is(err, e.cause) {
			return e.status, e.code
		}
	}
	return 0, ""
}

// Never echo wrapped driver errors, JSON values, policy paths or credentials.
func legacyDesktopFailure(w http.ResponseWriter, err error) bool {
	if unknownDesktopOutcome(err) {
		return desktopFailure(w, err)
	}
	for _, e := range desktopErrors {
		if errors.Is(err, e.cause) {
			fail(w, e.status, e.code, e.cause, nil)
			return false
		}
	}
	for _, known := range []error{errDisabled, machine.ErrConflict, errDenied, machine.ErrDesktopManualControl, machine.ErrDesktopObservationRequired} {
		if errors.Is(err, known) {
			respondError(w, known, nil)
			return false
		}
	}
	return desktopFailure(w, err)
}

func unknownDesktopOutcome(err error) bool {
	return errors.Is(err, machine.ErrDesktopOutcomeUnknown) || errors.Is(err, machine.ErrDesktopFrozen) ||
		errors.Is(err, machine.ErrMobileOutcomeUnknown) || errors.Is(err, machine.ErrMobileFrozen) ||
		errors.Is(err, machine.ErrOutcomeUnknown)
}

var strictErrors = []desktopRejection{
	{errDesktopRequest, http.StatusBadRequest, "invalid_request"},
	{errDenied, http.StatusForbidden, "denied"},
	{machine.ErrDesktopControlDenied, http.StatusForbidden, "denied"},
	{machine.ErrMobileControlDenied, http.StatusForbidden, "denied"},
	{v1.ErrElementStale, http.StatusConflict, v1.CodeElementStale},
	{machine.ErrDesktopStaleObservation, http.StatusConflict, v1.CodeObservationRequired},
	{machine.ErrMobileStaleObservation, http.StatusConflict, v1.CodeObservationRequired},
	{machine.ErrStrictDesktopLocked, http.StatusConflict, v1.CodeDesktopLocked},
	{machine.ErrStrictMobileLocked, http.StatusConflict, v1.CodeMobileLocked},
	{machine.ErrMobileSecureWindow, http.StatusConflict, v1.CodeSecureWindowBlocked},
	{machine.ErrMobileOrientation, http.StatusConflict, v1.CodeOrientationChanged},
	{machine.ErrDesktopCapturePermissionRequired, http.StatusForbidden, "screen_recording_permission_required"},
	{machine.ErrDesktopInputPermissionRequired, http.StatusForbidden, "accessibility_permission_required"},
	{v1.ErrCapabilityUnavailable, http.StatusConflict, v1.CodeCapabilityUnavailable},
	{machine.ErrDesktopEvidenceLost, http.StatusConflict, v1.CodeCapabilityUnavailable},
	{machine.ErrMobileEvidenceLost, http.StatusConflict, v1.CodeCapabilityUnavailable},
}

func desktopStatus(err error) (int, string) {
	var size *http.MaxBytesError
	switch {
	case unknownDesktopOutcome(err):
		return http.StatusServiceUnavailable, v1.CodeOutcomeUnknown
	case errors.As(err, &size):
		return http.StatusRequestEntityTooLarge, "too_large"
	}
	for _, e := range strictErrors {
		if errors.Is(err, e.cause) {
			return e.status, e.code
		}
	}
	return desktopResourceStatus(err)
}

func desktopResourceStatus(err error) (int, string) {
	if status, code := desktopError(err); code != "" {
		return status, code
	}
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, machine.ErrClosed), errors.Is(err, os.ErrNotExist), errors.Is(err, machine.ErrUnmanagedResource):
		return http.StatusNotFound, "not_found"
	case errors.Is(err, machine.ErrConflict), errors.Is(err, errComputerLimit), errors.Is(err, errComputerExists):
		return http.StatusConflict, "conflict"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, "timeout"
	case errors.Is(err, machine.ErrDesktopNotDelivered), errors.Is(err, machine.ErrMobileNotDelivered):
		return http.StatusBadRequest, "invalid_request"
	default:
		return http.StatusUnprocessableEntity, "operation_failed"
	}
}

// Return whether the transport failed, so an in-flight manual operation can
// release its lease even on a failed write of a rejection.
func desktopFailure(w http.ResponseWriter, err error) bool {
	status, code := desktopStatus(err)
	body := v1.Error{Code: code, Message: "desktop request failed: " + code}
	switch {
	case code == v1.CodeOutcomeUnknown:
		body.Retry = new(false)
	case errors.Is(err, machine.ErrDesktopNotDelivered), errors.Is(err, machine.ErrMobileNotDelivered), errors.Is(err, errDesktopRequest):
		body.Delivery, body.Retry = v1.DesktopDeliveryNotDelivered, new(false)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Print("GAM: failed to write desktop error response")
		return true
	}
	return false
}
