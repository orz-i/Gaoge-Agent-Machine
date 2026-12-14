package machine

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Optional raw evidence for an independent reviewer. Exclusive subdirectories
// prevent a partial rerun from silently reusing files from another trial.
type isolationEvidence struct {
	dir string
}

func newIsolationEvidence(t *testing.T) isolationEvidence {
	t.Helper()
	parent := os.Getenv("GAM_DESKTOP_PARALLEL_EVIDENCE_DIR")
	if parent == "" {
		return isolationEvidence{}
	}
	dir := filepath.Join(parent, filepath.Base(t.Name()))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Logf("dedicated test evidence in %s", dir)
	return isolationEvidence{dir}
}

func (e isolationEvidence) record(t *testing.T, name string, input io.Reader) io.Reader {
	t.Helper()
	if e.dir == "" {
		return input
	}
	f, err := os.OpenFile(filepath.Join(e.dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	})
	return io.TeeReader(input, f)
}

// Export frames outside the measured intervals. Only synthetic
// guest input, guest frames and relative monotonic times are retained.
func (a *isolationSeat) export(t *testing.T, b *isolationEditor, peak int64) {
	t.Helper()
	if a.evidence.dir == "" {
		return
	}
	var trace struct {
		Seat       [][2]time.Duration
		Actions    []isolationSpan
		FirstFrame time.Duration
		PeakBytes  int64
	}
	for _, r := range a.rounds {
		trace.Seat = append(trace.Seat, [2]time.Duration{r.sent.Sub(b.origin), r.received.Sub(b.origin)})
	}
	trace.Actions, trace.FirstFrame, trace.PeakBytes = b.spans, b.first, peak
	data, err := json.Marshal(trace)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(a.evidence.dir, "intervals.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	for i, frame := range b.frames {
		name := filepath.Join(a.evidence.dir, fmt.Sprintf("frame-%02d.png", i))
		if err := os.WriteFile(name, frame, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
