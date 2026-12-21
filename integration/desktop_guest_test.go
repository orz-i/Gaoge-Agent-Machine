package integration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
)

// Inspect only the disposable container, through the ordinary operation API.
// In particular, read the bytes on disk independently of the action receipt.
func (f *strictFixture) inspect(t *testing.T, script string) string {
	t.Helper()
	cmd := v1.Command{Args: []string{"/usr/bin/python3", "-IB", "-c", script}}
	r, err := f.local.SubmitOperation(f.ctx, f.ID, "inspect-"+rand.Text(), v1.OperationRequest{Commands: []v1.Command{cmd}})
	if err != nil {
		t.Fatal(err)
	}
	r = waitReceipt(t, f.ctx, f.local, f.ID, r.ID)
	if r.State != v1.OperationSucceeded {
		stderr, err := f.local.ReadOutput(f.ctx, f.ID, r.ID, "stderr", 0, 4096)
		t.Fatalf("guest inspection %s: %s %v", r.State, stderr.Data, err)
	}
	out, err := f.local.ReadOutput(f.ctx, f.ID, r.ID, "stdout", 0, 8192)
	if err != nil || !out.Complete {
		t.Fatalf("incomplete guest inspection output: %v", err)
	}
	return string(out.Data)
}

func (f *strictFixture) saved(t *testing.T) string {
	t.Helper()
	return f.inspect(t, `from pathlib import Path
import sys
draft, = Path('/tmp').glob('gam-desktop-*/note.txt')
sys.stdout.buffer.write(draft.read_bytes())`)
}

func (f *strictFixture) memoryPeak(t *testing.T) {
	t.Helper()
	data := f.inspect(t, `from pathlib import Path
root = Path('/sys/fs/cgroup')
print(next(p for p in (root/'memory.peak', root/'memory/memory.max_usage_in_bytes') if p.is_file()).read_text().strip(), end='')`)
	peak, err := strconv.ParseUint(data, 10, 64)
	if err != nil || peak == 0 {
		t.Fatalf("invalid guest cgroup peak %q: %v", data, err)
	}
	t.Logf("container peak before machine restart (including inspection commands): %d bytes", peak)
}

func (f *strictFixture) reclaimed(t *testing.T) {
	t.Helper()
	// The check itself runs in the guest. Ignore its Python process only.
	if got := f.inspect(t, `from pathlib import Path
import os, time
patterns = ('gam-desktop-*', 'xvfb-run.*', '.X*-lock', '.X11-unix/X*')
deadline = time.monotonic() + 7
while True:
    left = [p for pattern in patterns for p in Path('/tmp').glob(pattern)]
    for proc in Path('/proc').glob('[0-9]*/comm'):
        try:
            if int(proc.parent.name) != os.getpid() and proc.read_text().strip() in ('node', 'Xvfb', 'wish', 'wish8.6', 'python3', 'python3.11'):
                left.append(proc)
        except FileNotFoundError:
            pass
    if not left:
        break
    if time.monotonic() > deadline:
        raise RuntimeError(left)
    time.sleep(.05)
print('clean', end='')`); got != "clean" {
		t.Fatalf("desktop resources not reclaimed: %q", got)
	}
}

func numberedLines(first, count int) string {
	var text strings.Builder
	for i := first; i < first+count; i++ {
		fmt.Fprintf(&text, "%04d:中文-GAM\n", i) // 16 bytes, 16 unique lines per batch.
	}
	return text.String()
}

func (s *strictEditor) startLongEdit(t *testing.T, ctx context.Context, long string, interval time.Duration) <-chan error {
	t.Helper()
	a := s.prepare(desktopType(long))
	finished := make(chan error, 1)
	go func() {
		_, err := s.handle.Action(ctx, a)
		finished <- err
	}()
	// The direct listener must see the same lease even during a tunnel action.
	for {
		list, err := s.local.DiscoverDesktops(ctx, s.ID)
		if err != nil || len(list.Desktops) != 1 || list.Desktops[0].ID != s.state.ID {
			t.Fatalf("in-flight desktop lost: %v", err)
		}
		if list.Desktops[0].ObservationNeeded {
			break
		}
		select {
		case err := <-finished:
			t.Fatalf("action ended before admission was observed: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	select {
	case err := <-finished:
		t.Fatalf("action ended before takeover: %v (four batches took %s)", err, interval)
	case <-time.After(interval):
	}
	return finished
}

func (s *strictEditor) savedPrefix(t *testing.T, before, long string) string {
	t.Helper()
	s.act(t, desktopClick(60, 24), "verified")
	prefix, ok := strings.CutPrefix(s.saved(t), before)
	if !ok || len(prefix) == 0 || len(prefix) >= len(long) || len(prefix)%256 != 0 || !strings.HasPrefix(long, prefix) {
		t.Fatalf("expected a proper prefix of %d bytes in complete batches, saved %d", len(long), len(prefix))
	}
	return prefix
}

func (f *strictFixture) interrupt(t *testing.T, ep desktopEndpoint) {
	t.Helper()
	s := f.open(t, ep, idleEditor)
	ctx, cancel := context.WithTimeout(f.ctx, 30*time.Second)
	defer cancel()
	// A second X11 client invalidates isolation. Use an acknowledged four-batch
	// edit to time the takeover, then require proof on disk of a real partial
	// sixteen-batch write. Timing alone is never a successful interruption.
	baseline, long := numberedLines(1, 64), numberedLines(65, 256)
	start := time.Now()
	result, err := s.handle.Action(ctx, s.prepare(desktopType(baseline)))
	interval := time.Since(start)
	if err != nil || result.Delivery != "verified" {
		t.Fatalf("initial multi-batch edit: %v", err)
	}
	s.observe(t)
	finished := s.startLongEdit(t, ctx, long, interval)
	elapsed := s.transfer(t, "manual")
	select {
	case err := <-finished:
		checkDesktopUnknown(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Save twice with a manual marker in between. A delayed agent batch or a
	// duplicate after the handoff would change the exact prefix or suffix.
	prefix := s.savedPrefix(t, baseline, long)
	marker := "[321] Manual 手动"
	s.act(t, desktopType(marker), "verified")
	s.act(t, desktopClick(60, 24), "verified")
	if got := f.saved(t); got != baseline+prefix+marker {
		t.Fatalf("post-handoff draft changed: got %d bytes, want %d", len(got), len(baseline+prefix+marker))
	}
	t.Logf("signed takeover to new token %s, interrupted after %d/%d bytes", elapsed, len(prefix), len(long))
	s.disconnect(t, baseline+prefix+marker, interval)
	s.close(t)
}

func (s *strictEditor) disconnect(t *testing.T, before string, interval time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	long := numberedLines(322, 256)
	finished := s.startLongEdit(t, ctx, long, interval)
	start := time.Now()
	cancel() // Drop the in-flight HTTP request. The Hub forwards req_cancel.
	err := <-finished
	checkDesktopUnknown(t, err)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("manual action lost its cancellation cause: %v", err)
	}
	deadline, stop := context.WithTimeout(s.ctx, 8*time.Second)
	defer stop()
	for {
		state, err := s.handle.Refresh(deadline)
		if err != nil || state.ControlOwner != "manual" || state.Control.Token != "" || !state.ObservationNeeded {
			t.Fatalf("lost manual ownership after disconnect: %v", err)
		}
		if state.ControlEpoch > s.state.ControlEpoch {
			if state.ControlEpoch != s.state.ControlEpoch+1 {
				t.Fatal("unexpected manual disconnect epoch")
			}
			s.state.ControlEpoch = state.ControlEpoch
			break
		}
		select {
		case <-deadline.Done():
			t.Fatal("manual disconnect did not retire its token")
		case <-time.After(20 * time.Millisecond):
		}
	}
	elapsed := time.Since(start)
	// The old manual token cannot return control even with a fresh signature.
	req := v1.DesktopStrictControl{Owner: "agent", ExpectedEpoch: s.state.ControlEpoch, ControlToken: s.state.Control.Token}
	sig := s.signature(t, req.Owner, req.ExpectedEpoch)
	s.rejectPost(t, s.ep, "/"+s.state.ID+"/control", req, http.Header{desktopauth.AuthorizationHeader: {sig}}, 403)
	s.transfer(t, "manual")
	prefix := s.savedPrefix(t, before, long)
	s.transfer(t, "agent")
	marker := "[578] Agent 继续"
	s.act(t, desktopType(marker), "verified")
	s.act(t, desktopClick(60, 24), "verified")
	if got := s.saved(t); got != before+prefix+marker {
		t.Fatal("draft changed after manual disconnect, reclaim and return")
	}
	t.Logf("manual disconnect to observed epoch change %s, interrupted after %d/%d bytes", elapsed, len(prefix), len(long))
}
