package hostdesktop

import (
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
)

var (
	ErrClosed              = lifecycle.ErrClosed
	ErrManualControl       = control.ErrManualControl
	ErrObservationRequired = control.ErrObservationRequired
)
