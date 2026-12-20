package desktopauth

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

const readOnlyPolicy = `{"version":1,"interactive":["read_only"]}`

func writePolicy(t *testing.T, path, body string) {
	t.Helper()
	if err := platform.WritePrivateFile(path, []byte(body)); err != nil {
		t.Fatal(err)
	}
}

func TestReauthorizePinsOperatorAndAcceptedScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "policy.json")
	doc := managedDocument(t)
	writePolicy(t, path, marshal(t, doc))
	s, err := Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	initial, err := s.Read(false)
	if err != nil {
		t.Fatal(err)
	}
	g := doc.Managed[0]
	if err := initial.Reauthorize(g.Target, g.Accepted); err != nil {
		t.Fatal(err)
	}
	doc.Managed[0].Accepted.Actions = g.Accepted.Actions[:1]
	writePolicy(t, path, marshal(t, doc))
	if err := initial.Reauthorize(g.Target, g.Accepted); err == nil {
		t.Fatal("live grant ignored scope reduction")
	}
	doc.Managed[0] = g
	newKey, _ := operator(t)
	*doc.OperatorPublicKey = base64.StdEncoding.EncodeToString(newKey)
	writePolicy(t, path, marshal(t, doc))
	if err := initial.Reauthorize(g.Target, g.Accepted); err == nil {
		t.Fatal("manual lease survived a change of operator")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := initial.Reauthorize(g.Target, g.Accepted); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file disappearance: %v", err)
	}
}

func TestReauthorizeUsesReplacementExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "private", "policy.json")
		doc := managedDocument(t)
		g := doc.Managed[0]
		writePolicy(t, path, marshal(t, doc))
		src, err := Open(path, "")
		if err != nil {
			t.Fatal(err)
		}
		admitted, err := src.Read(false)
		if err != nil {
			t.Fatal(err)
		}
		replace := func(expiry string) error {
			doc.Managed[0].ExpiresAt = expiry
			writePolicy(t, path, marshal(t, doc))
			return admitted.Reauthorize(g.Target, g.Accepted)
		}
		for _, bad := range []string{"2030-01-01T1:00:00Z", "2030-01-01T01:00:00,1Z", "2030-01-01T01:00:00.1234567890Z", "2030-01-01T01:00:00+01:60"} {
			if err := replace(bad); err == nil || err.Error() != "invalid desktop policy: managed[0]: expiresAt must be an RFC 3339 timestamp" {
				t.Fatalf("malformed replacement expiry %q: %v", bad, err)
			}
		}
		var parseErr *time.ParseError
		if err := replace("2030-02-30T00:00:00Z"); !errors.As(err, &parseErr) || !strings.HasPrefix(err.Error(), "invalid desktop policy: managed[0]: expiresAt: ") {
			t.Fatalf("invalid calendar date lost its diagnostic: %v", err)
		}
		expires := time.Now().Add(time.Second + time.Nanosecond).In(time.FixedZone("offset", 19800))
		if err := replace(expires.Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		if err := admitted.Reauthorize(g.Target, g.Accepted); err != nil {
			t.Fatalf("grant expired early: %v", err)
		}
		time.Sleep(time.Nanosecond)
		if !admitted.Allows(g.Target, g.Accepted) || admitted.Reauthorize(g.Target, g.Accepted) == nil {
			t.Fatal("original grant bypassed the earlier replacement expiry")
		}
	})
}

func TestSourceRevocationAndFileLoss(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "policy.json")
	workspace := t.TempDir()
	writePolicy(t, path, readOnlyPolicy)
	s, err := Open(path, workspace)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := s.Read(true); err != nil || !p.MayDiscover("local") {
		t.Fatalf("initial read: %v", err)
	}
	writePolicy(t, path, `{"version":1}`)
	if p, err := s.Read(true); err != nil || p.MayDiscover("local") {
		t.Fatalf("revocation: %v", err)
	}
	for _, invalid := range []string{``, `{"version":1,"bad":1}`, readOnlyPolicy + strings.Repeat(" ", maxPolicyBytes)} {
		writePolicy(t, path, invalid)
		if p, err := s.Read(true); err == nil || p.MayDiscover("local") {
			t.Fatal("malformed replacement usable")
		}
		if _, err := Open(path, workspace); err == nil {
			t.Fatal("invalid startup policy accepted")
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if p, err := s.Read(true); !errors.Is(err, os.ErrNotExist) || p.MayDiscover("local") {
		t.Fatalf("missing policy did not fail closed: %v", err)
	}
	if p, err := (Source{}).Read(true); err == nil || p.MayDiscover("local") {
		t.Fatal("uninitialized policy allowed discovery")
	}
}

func TestPolicyRequiresPrivateRegularFileOutsideWorkspace(t *testing.T) {
	workspace := t.TempDir()
	inside := filepath.Join(workspace, "private", "inside.json")
	writePolicy(t, inside, readOnlyPolicy)
	if _, err := Open(inside, workspace); !errors.Is(err, errInWorkspace) {
		t.Fatalf("workspace policy: %v", err)
	}
	path := filepath.Join(t.TempDir(), "private", "policy.json")
	writePolicy(t, path, readOnlyPolicy)
	s, err := Open(path, workspace)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(workspace, "hardlink")
	if err := os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(true); !errors.Is(err, errLinked) {
		t.Fatalf("workspace hardlink: %v", err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(true); err == nil {
		t.Fatal("directory accepted as policy")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	writePolicy(t, path, readOnlyPolicy)
	dir := filepath.Dir(path)
	if err := os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	writePolicy(t, path, readOnlyPolicy)
	if _, err := s.Read(true); err == nil {
		t.Fatal("accepted replacement of trusted directory")
	}
}

func TestOpenPrivateFilePinsRequiredPolicySource(t *testing.T) {
	workspace := t.TempDir()
	if _, err := OpenPrivateFile("", workspace); err == nil {
		t.Fatal("empty private policy path accepted")
	}
	path := filepath.Join(t.TempDir(), "private", "policy.json")
	writePolicy(t, path, readOnlyPolicy)
	source, err := OpenPrivateFile(path, workspace)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckLocation(path, workspace); err != nil {
		t.Fatalf("outside policy location rejected: %v", err)
	}
	data, err := source.ReadRaw()
	if err != nil || string(data) != readOnlyPolicy {
		t.Fatalf("private policy read: %q %v", data, err)
	}
	inside := filepath.Join(workspace, "private", "policy.json")
	writePolicy(t, inside, readOnlyPolicy)
	if err := CheckLocation(inside, workspace); !errors.Is(err, errInWorkspace) {
		t.Fatalf("workspace policy location: %v", err)
	}
}

func TestPolicyUnixAliasesAndPermissionChanges(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions and symbolic links")
	}
	workspace := t.TempDir()
	inside := filepath.Join(workspace, "private", "inside.json")
	writePolicy(t, inside, readOnlyPolicy)
	dir := filepath.Join(t.TempDir(), "private")
	path := filepath.Join(dir, "policy.json")
	writePolicy(t, path, readOnlyPolicy)
	for _, link := range []struct{ path, target, name string }{
		{filepath.Join(dir, "link-in"), filepath.Dir(inside), "inside.json"},
		{filepath.Join(workspace, "link-out"), dir, "policy.json"},
	} {
		if err := os.Symlink(link.target, link.path); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(filepath.Join(link.path, link.name), workspace); !errors.Is(err, errInWorkspace) {
			t.Errorf("workspace alias %q: %v", link.path, err)
		}
	}
	s, err := Open(path, workspace)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []string{path, dir} {
		if err := os.Chmod(item, 0o755); err != nil {
			t.Fatal(err)
		}
		if p, err := s.Read(true); !errors.Is(err, platform.ErrNotPrivate) || p.MayDiscover("local") {
			t.Fatalf("failed to reject public policy %q: %v", item, err)
		}
		if err := os.Chmod(item, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inside, path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(true); err == nil {
		t.Fatal("followed policy symlink into workspace")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	writePolicy(t, path, readOnlyPolicy)
	moved := filepath.Join(workspace, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Read(true); err == nil {
		t.Fatal("accepted the original directory after it moved into the workspace")
	}
}

func TestConcurrentPolicyReadsDuringRotation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "private", "policy.json")
	writePolicy(t, path, readOnlyPolicy)
	s, err := Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 12 {
				p, err := s.Read(true)
				if err != nil && p.MayDiscover("local") {
					t.Errorf("failed read returned an admitted policy: %v", err)
				}
			}
		})
	}
	defer wg.Wait()
	for range 4 {
		writePolicy(t, path, `{"version":1}`)
		writePolicy(t, path, readOnlyPolicy)
	}
}
