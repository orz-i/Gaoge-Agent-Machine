//go:build !windows

package machine

// OpenWSLC is only supported on Windows hosts with WSL Containers installed.
func OpenWSLC(WSLCOptions) (*WSLC, error) {
	return nil, ErrUnsupportedPlatform
}

// OpenScopedWSLC is only supported on Windows hosts with WSL Containers installed.
func OpenScopedWSLC(WSLCOptions, string) (*WSLC, error) {
	return nil, ErrUnsupportedPlatform
}
