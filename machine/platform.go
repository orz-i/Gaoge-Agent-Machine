package machine

import "github.com/orz-i/Gaoge-Agent-Machine/internal/platform"

// ErrUnsupportedPlatform reports a host primitive that is not yet implemented
// on this operating system. On Windows this is the durable Operation worker:
// Operations.Submit returns it. Docker-backed machines do not depend on it.
var ErrUnsupportedPlatform = platform.ErrUnsupported
