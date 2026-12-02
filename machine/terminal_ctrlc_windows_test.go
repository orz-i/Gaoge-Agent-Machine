package machine

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWindowsCreateWithCtrlCRestoresState(t *testing.T) {
	setIgnored := func(t *testing.T, ignored bool) {
		t.Helper()
		if err := setConsoleCtrlCIgnored(ignored); err != nil {
			t.Fatal(err)
		}
	}
	initial := ignoresCtrlC()
	t.Cleanup(func() { setIgnored(t, initial) })
	failure := errors.New("create failed")
	for _, tt := range []struct {
		name    string
		ignored bool
	}{{"enabled", false}, {"ignored", true}} {
		t.Run(tt.name, func(t *testing.T) {
			setIgnored(t, tt.ignored)
			for _, want := range []error{nil, failure} {
				got := createWithCtrlC(func() error {
					if ignoresCtrlC() {
						t.Error("child would inherit ignored Ctrl+C")
					}
					return want
				})
				if !errors.Is(got, want) || ignoresCtrlC() != tt.ignored {
					t.Fatalf("create returned %v, want %v; ignored = %v, want %v", got, want, ignoresCtrlC(), tt.ignored)
				}
			}
			func() {
				defer func() {
					got := recover()
					gotErr, ok := got.(error)
					if !ok || !errors.Is(gotErr, failure) {
						t.Errorf("create panic = %v, want %v", got, failure)
					}
				}()
				if err := createWithCtrlC(func() error { panic(failure) }); err != nil {
					t.Error(err)
				}
				t.Error("create returned instead of propagating its panic")
			}()
			if ignoresCtrlC() != tt.ignored {
				t.Fatal("panic did not restore Ctrl+C state")
			}

			const workers = 16
			var active atomic.Int32
			results := make(chan error, workers)
			start := make(chan struct{})
			for range workers {
				go func() {
					<-start
					results <- createWithCtrlC(func() error {
						n := active.Add(1)
						defer active.Add(-1)
						if n != 1 {
							return errors.New("concurrent Ctrl+C state changes")
						}
						time.Sleep(time.Millisecond)
						if ignoresCtrlC() {
							return errors.New("child would inherit ignored Ctrl+C")
						}
						return failure
					})
				}()
			}
			close(start)
			for range workers {
				if err := <-results; !errors.Is(err, failure) {
					t.Error(err)
				}
			}
			if ignoresCtrlC() != tt.ignored {
				t.Fatal("concurrent creates did not restore Ctrl+C state")
			}
		})
	}
}

// A terminal program receives the Ctrl+C typed into its pseudoconsole even
// when GAM itself ignores Ctrl+C, as it does when started with
// CREATE_NEW_PROCESS_GROUP; the ignore state of GAM is kept.
func TestWindowsTerminalCtrlCWhileIgnored(t *testing.T) {
	ignored := ignoresCtrlC()
	t.Cleanup(func() {
		if err := setConsoleCtrlCIgnored(ignored); err != nil {
			t.Error(err)
		}
	})
	if err := setConsoleCtrlCIgnored(true); err != nil {
		t.Fatal(err)
	}
	if !ignoresCtrlC() {
		t.Fatal("ConsoleFlags does not report the ignored Ctrl+C state")
	}
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	term, err := m.StartTerminal(ctx, Command{Args: []string{"ping.exe", "-n", "60", "127.0.0.1"}}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, term)
	if !ignoresCtrlC() {
		t.Fatal("starting a terminal changed the Ctrl+C state of this process")
	}
	var mu sync.Mutex
	var out bytes.Buffer
	go func() {
		b := make([]byte, 4096)
		for {
			n, err := term.Read(b)
			mu.Lock()
			out.Write(b[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	text := func() string { mu.Lock(); defer mu.Unlock(); return out.String() }
	for deadline := time.Now().Add(15 * time.Second); strings.Count(text(), "127.0.0.1") < 3; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("ping not running: %q", text())
		}
	}
	if _, err = term.Write([]byte("\x03")); err != nil {
		t.Fatal(err)
	}
	interrupted := time.Now()
	r, err := term.Wait(ctx)
	if err != nil || r.Cancelled || time.Since(interrupted) > 10*time.Second {
		t.Fatalf("Ctrl+C did not stop ping: %+v %v after %v", r, err, time.Since(interrupted))
	}
}
