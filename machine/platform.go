package machine

import "github.com/orz-i/Gaoge-Agent-Machine/internal/platform"

// ErrUnsupportedPlatform reports a host primitive (local process, PTY,
// durable Operation state) that is not yet implemented on this operating
// system. Docker-backed machines do not depend on these primitives.
var ErrUnsupportedPlatform = platform.ErrUnsupported
