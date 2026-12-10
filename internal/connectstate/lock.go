package connectstate

import (
	"errors"
	"fmt"
	"os"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func lockRuntime(path string) (*os.File, error) {
	f, err := platform.CreatePrivateFile(path)
	if errors.Is(err, os.ErrExist) {
		f, err = os.OpenFile(path, os.O_RDWR, 0)
	}
	if err != nil {
		return nil, err
	}
	if err := platform.CheckPrivateFile(f); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	if err := lockFile(f); err != nil {
		return nil, errors.Join(fmt.Errorf("connect state directory is already in use or cannot be locked: %w", err), f.Close())
	}
	return f, nil
}
