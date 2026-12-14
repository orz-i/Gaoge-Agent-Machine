// Package control coordinates input ownership, observations and events for computer surfaces.
package control

import "errors"

var (
	ErrManualControl       = errors.New("browser is under manual control")
	ErrObservationRequired = errors.New("browser page changed; capture a fresh snapshot or screenshot before acting")
)
