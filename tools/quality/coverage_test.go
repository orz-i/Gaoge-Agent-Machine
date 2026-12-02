package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCoverageProfileMergesSharedBlocksAcrossTestPackages(t *testing.T) {
	// -coverpkg repeats a product block in several test-package profiles.
	// Count each block once, covered if any package executed it.
	profile := "mode: atomic\n" +
		"example/machine/a.go:2.1,4.2 4 0\n" +
		"example/machine/b.go:8.1,9.2 6 0\n" +
		"example/machine/a.go:2.1,4.2 4 2\n" +
		"example/machine/a.go:2.1,4.2 4 0\n" +
		"example/machine/b.go:8.1,9.2 6 0\n"
	got, err := parseCoverageProfile(strings.NewReader(profile))
	if err != nil || got != (coverageCounts{Covered: 4, Total: 10}) {
		t.Fatalf("shared-block coverage = %+v, %v", got, err)
	}
}

func TestCoverageProfileModesAndWindowsPaths(t *testing.T) {
	for _, mode := range []string{"set", "count", "atomic"} {
		t.Run(mode, func(t *testing.T) {
			profile := "mode: " + mode + "\r\nC:\\source dir\\a.go:2.1,4.2 4 1\r\nC:\\source dir\\a.go:5.1,5.2 6 0\r\n"
			got, err := parseCoverageProfile(strings.NewReader(profile))
			if err != nil || got != (coverageCounts{Covered: 4, Total: 10}) {
				t.Fatalf("coverage = %+v, %v", got, err)
			}
		})
	}
}

func TestCoverageProfileRejectsMissingInvalidAndEmptyInput(t *testing.T) {
	for _, profile := range []string{
		"", "file.go:1.1,1.2 1 1\n", "mode: unsupported\n", "mode: atomic\n",
		"mode: atomic\n\n", "mode: atomic\nmode: atomic\n",
		"mode: atomic\na.go:1.1,1.2 0 1\n",
		"mode: atomic\na.go:1.1,1.2 -1 1\n", "mode: atomic\na.go:1.1,1.2 1 -1\n",
		"mode: atomic\na.go:1.1,1.2 NaN 1\n", "mode: atomic\na.go:1.1,1.2 1 NaN\n",
		"mode: atomic\na.go:1.1,1.2 18446744073709551616 1\n",
		"mode: atomic\na.go:1.1,1.2 1 18446744073709551616\n",
		"mode: atomic\na.go:0.1,1.2 1 1\n", "mode: atomic\na.go:1.0,1.2 1 1\n",
		"mode: atomic\na.go:2.1,1.2 1 1\n", "mode: atomic\na.go:1.3,1.2 1 1\n",
		"mode: atomic\na.go:1.1,1.0 1 1\n", "mode: atomic\na.go:1.1,1 1 1\n",
		"mode: atomic\na.go:1.1.2,1.3 1 1\n", "mode: atomic\na.go:1.1,1.3,2.1 1 1\n",
		"mode: atomic\n:1.1,1.2 1 1\n", "mode: atomic\na.go:1.1,1.2 1\n",
		"mode: atomic\na.go:1.1,1.2 1 1 trailing\n",
		"mode: atomic\na.go:1.1,1.2 1 1\na.go:1.1,1.2 2 1\n",
	} {
		if _, err := parseCoverageProfile(strings.NewReader(profile)); err == nil {
			t.Errorf("accepted invalid profile %q", profile)
		}
	}
}

func TestCoverageProfileRejectsOverflowAndReadFailure(t *testing.T) {
	profile := fmt.Sprintf("mode: atomic\na.go:1.1,1.2 %d 1\na.go:2.1,2.2 1 1\n", uint64(math.MaxUint64))
	if _, err := parseCoverageProfile(strings.NewReader(profile)); err == nil {
		t.Fatal("accepted overflowing statement total")
	}
	wantErr := errors.New("profile read failed")
	input := io.MultiReader(strings.NewReader("mode: atomic\na.go:1.1,1.2 1 1\n"), failingCoverageReader{wantErr})
	if _, err := parseCoverageProfile(input); !errors.Is(err, wantErr) {
		t.Fatalf("lost read error: %v", err)
	}
}

type failingCoverageReader struct{ err error }

func (r failingCoverageReader) Read([]byte) (int, error) { return 0, r.err }

func TestCoverageComparisonRejectsRoundedDecreaseAndAvoidsOverflow(t *testing.T) {
	for _, tc := range []struct {
		name              string
		current, baseline coverageCounts
		decreased         bool
	}{
		{"rounded decrease", coverageCounts{4999, 10000}, coverageCounts{5000, 10000}, true},
		{"same ratio", coverageCounts{2, 4}, coverageCounts{1, 2}, false},
		{"increase", coverageCounts{5001, 10000}, coverageCounts{5000, 10000}, false},
		{"zero coverage", coverageCounts{0, 100}, coverageCounts{0, 10}, false},
		{"128-bit product", coverageCounts{math.MaxUint64 - 2, math.MaxUint64 - 1}, coverageCounts{math.MaxUint64 - 1, math.MaxUint64}, true},
		{"128-bit equality", coverageCounts{math.MaxUint64, math.MaxUint64}, coverageCounts{math.MaxUint64 - 1, math.MaxUint64 - 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.current.lessThan(tc.baseline); got != tc.decreased {
				t.Fatalf("%+v less than %+v = %v", tc.current, tc.baseline, got)
			}
		})
	}
}

func TestCoverageCountsReportPreservesRawIntegers(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "coverage.out")
	if _, err := readCoverageProfile(profile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing profile: %v", err)
	}
	if err := os.WriteFile(profile, []byte("mode: atomic\na.go:1.1,1.2 4999 1\na.go:2.1,2.2 5001 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	counts, err := readCoverageProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(t.TempDir(), "coverage-counts.json")
	if err := writeJSON(report, counts); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	var recorded coverageCounts
	if err := json.Unmarshal(data, &recorded); err != nil || recorded != (coverageCounts{Covered: 4999, Total: 10000}) {
		t.Fatalf("raw counts = %+v, %v; report: %s", recorded, err, data)
	}
}
