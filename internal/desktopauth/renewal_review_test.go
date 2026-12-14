package desktopauth

import (
	"encoding/base64"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestManagedRenewalCannotExtendAnAdmittedGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "private", "policy.json")
		doc := managedDocument(t)
		pub, key := operator(t)
		*doc.OperatorPublicKey = base64.StdEncoding.EncodeToString(pub)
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
		change := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
		sig, err := SignControl(key, g.MachineID, "s", change.Owner, change.ExpectedEpoch)
		if err != nil {
			t.Fatal(err)
		}
		check := func(p Policy) error {
			return p.AuthorizeControl(g.Target, g.Accepted, "s", change, []string{sig})
		}
		doc.Managed[0].ExpiresAt = time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339Nano)
		writePolicy(t, path, marshal(t, doc))
		if err := check(admitted); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour) // The original approval expires on the synthetic clock.
		if check(admitted) == nil || admitted.Reauthorize(g.Target, g.Accepted) == nil {
			t.Fatal("a replacement policy extended the original session's authority")
		}
		current, err := src.Read(false)
		if err != nil || !current.Allows(g.Target, g.Accepted) {
			t.Fatalf("renewal should be available for new sessions, got %v", err)
		}
	})
}
