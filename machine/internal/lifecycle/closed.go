// Package lifecycle holds machine lifecycle errors shared by internal backends.
package lifecycle

import "errors"

var ErrClosed = errors.New("machine is closed")
