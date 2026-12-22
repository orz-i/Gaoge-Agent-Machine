// Package localtest builds disposable management snapshots for clients that
// exercise local.Discover, including the private Windows ACL checks.
package localtest

import (
	"encoding/json"
	"path/filepath"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

// NewState writes only to a new test-owned directory. The supplied status is
// intentionally not normalized, so callers can test incompatible reports.
func NewState(t testing.TB, token string, status v1.ConnectStatus) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "gam")
	if err := connectstate.PersistToken(dir, token); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.WritePrivateFile(filepath.Join(dir, connectstate.ManagementFile), raw); err != nil {
		t.Fatal(err)
	}
	return dir
}
