package machine

import (
	"context"
	"errors"
	"io"
	"time"
)

type pipeProcessTransport struct {
	stdin     io.WriteCloser
	stdout    io.ReadCloser
	onTimeout func() error
}

func (t *pipeProcessTransport) WriteFrame(data []byte, deadline time.Duration) error {
	done := make(chan error, 1)
	go func() {
		_, err := t.stdin.Write(data)
		done <- err
	}()
	timer := time.NewTimer(deadline)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		if t.onTimeout != nil {
			return errors.Join(context.DeadlineExceeded, t.onTimeout())
		}
		return errors.Join(context.DeadlineExceeded, t.stdin.Close())
	}
}

func (t *pipeProcessTransport) ReadFrames(dst *io.PipeWriter) {
	_, err := io.Copy(dst, t.stdout)
	_ = dst.CloseWithError(err)
}
