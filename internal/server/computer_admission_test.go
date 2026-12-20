package server

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestEvidenceLostErrorKeepsStrictSurfaceKind(t *testing.T) {
	if err := evidenceLostError("desktop"); !errors.Is(err, machine.ErrDesktopEvidenceLost) {
		t.Fatalf("desktop evidence error = %v", err)
	}
	if err := evidenceLostError("mobile"); !errors.Is(err, machine.ErrMobileEvidenceLost) {
		t.Fatalf("mobile evidence error = %v", err)
	}
}

func TestComputerConcurrentAdmissionLimits(t *testing.T) {
	s := newLocalTestServer(t)
	var starts atomic.Int32
	open := func(mid, kind string) error {
		_, err := s.openComputer(desktopHTTP("POST", "/", nil, nil), mid, kind, func(c *computerSession) error {
			starts.Add(1)
			if kind == "browser" {
				c.browser = &liveFakeBrowser{}
			}
			return nil
		})
		return err
	}
	for _, kind := range []string{"desktop", "browser"} {
		if err := open("local", kind); err != nil {
			t.Fatal(err)
		}
		if err := open("local", kind); !errors.Is(err, errComputerExists) {
			t.Fatalf("duplicate %s admission: %v", kind, err)
		}
	}
	results := make(chan error, 12)
	for i := range cap(results) {
		go func() { results <- open(fmt.Sprintf("%064x", i), "desktop") }()
	}
	var admitted int
	for range cap(results) {
		if err := <-results; err == nil {
			admitted++
		} else if !errors.Is(err, errComputerLimit) {
			t.Fatalf("unexpected admission error: %v", err)
		}
	}
	if admitted != 6 || starts.Load() != 8 {
		t.Fatalf("admitted %d additional desktops, started %d total", admitted, starts.Load())
	}
}
