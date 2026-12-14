package desktopauth

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func operator(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return public, private
}

func TestOperatorSignatureBindsOneTransfer(t *testing.T) {
	pub, priv := operator(t)
	other, _ := operator(t)
	value, err := SignControl(priv, "local", "session-1", "manual", 19)
	if err != nil {
		t.Fatal(err)
	}
	signature, err := base64.StdEncoding.DecodeString(value)
	if err != nil || !ed25519.Verify(pub, []byte("gam.desktop.control.v1\nlocal\nsession-1\nmanual\n19"), signature) {
		t.Fatalf("signature not interoperable with external signer: %v", err)
	}
	values := []string{value}
	if err := VerifyControl(pub, "local", "session-1", "manual", 19, values); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		machine, session, owner string
		epoch                   uint64
	}{
		{"other", "session-1", "manual", 19},
		{"local", "session-2", "manual", 19},
		{"local", "session-1", "agent", 19},
		{"local", "session-1", "manual", 20},
	} {
		if VerifyControl(pub, tc.machine, tc.session, tc.owner, tc.epoch, values) == nil {
			t.Fatalf("authorization reused for %+v", tc)
		}
	}
	for _, key := range []ed25519.PublicKey{other, nil, pub[:31]} {
		if VerifyControl(key, "local", "session-1", "manual", 19, values) == nil {
			t.Fatal("accepted wrong operator key")
		}
	}
	signature[0] ^= 1
	for _, headers := range [][]string{
		nil,
		{""},
		{"Bearer automation"},
		{"manual-token"},
		{value, value},
		{value + "," + value},
		{value + "\n"},
		{strings.Repeat("!", len(value))},
		{base64.StdEncoding.EncodeToString(signature)},
	} {
		if VerifyControl(pub, "local", "session-1", "manual", 19, headers) == nil {
			t.Fatalf("accepted invalid headers %q", headers)
		}
	}
}

func TestOperatorRejectsMalformedInputs(t *testing.T) {
	pub, priv := operator(t)
	for _, tc := range []struct {
		machine, session, owner string
		epoch                   uint64
	}{
		{"", "s", "manual", 1},
		{"m", "", "manual", 1},
		{"m", "s", "Manual", 1},
		{"m", "s", "manual", 0},
		{"m\ns", "s", "agent", 2},
		{"m", "s\nx", "agent", 2},
	} {
		if _, err := SignControl(priv, tc.machine, tc.session, tc.owner, tc.epoch); err == nil {
			t.Errorf("signed invalid fields: %+v", tc)
		}
		if VerifyControl(pub, tc.machine, tc.session, tc.owner, tc.epoch, nil) == nil {
			t.Errorf("verified invalid fields: %+v", tc)
		}
	}
	priv[32] ^= 1
	for _, key := range []ed25519.PrivateKey{nil, priv[:32], priv} {
		if _, err := SignControl(key, "m", "s", "manual", 1); err == nil {
			t.Fatal("signed with malformed key")
		}
	}
	// Non-canonical, off-curve and torsion points must not be trusted keys.
	order8, err := hex.DecodeString("26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05")
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range [][]byte{bytes.Repeat([]byte{255}, 32), make([]byte, 32), append([]byte{1}, make([]byte, 31)...), append([]byte{2}, make([]byte, 31)...), order8} {
		if validPublicKey(key) {
			t.Errorf("invalid operator key accepted: %x", key)
		}
	}
}

func TestAuthorizeControlChecksBindingAndCurrentKey(t *testing.T) {
	pub, priv := operator(t)
	other, _ := operator(t)
	path := filepath.Join(t.TempDir(), "private", "policy.json")
	rotate := func(key ed25519.PublicKey) {
		writePolicy(t, path, `{"version":1,"interactive":["shared","read_only"],"operatorPublicKey":"`+base64.StdEncoding.EncodeToString(key)+`"}`)
	}
	rotate(pub)
	source, err := Open(path, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	policy, err := source.Read(true)
	if err != nil {
		t.Fatal(err)
	}
	local := Target{MachineID: "local"}
	shared := hostProfile("shared")
	for _, req := range []v1.DesktopStrictControl{
		{Owner: "manual", ExpectedEpoch: 1},
		{Owner: "manual", ExpectedEpoch: 2},
		{Owner: "agent", ExpectedEpoch: 3, ControlToken: "current-token"},
	} {
		sig, err := SignControl(priv, "local", "s", req.Owner, req.ExpectedEpoch)
		if err != nil {
			t.Fatal(err)
		}
		values := []string{sig}
		if err := policy.AuthorizeControl(local, shared, "s", req, values); err != nil {
			t.Fatal(err)
		}
		if policy.AuthorizeControl(local, hostProfile("read_only"), "s", req, values) == nil ||
			policy.AuthorizeControl(local, hostProfile("targeted"), "s", req, values) == nil ||
			policy.AuthorizeControl(local, shared, "s", req, []string{req.ControlToken}) == nil {
			t.Fatal("operator, grant or token boundary bypassed")
		}
		rotate(other)
		if err := policy.AuthorizeControl(local, shared, "s", req, values); err == nil {
			t.Fatal("signature valid after operator rotation")
		}
		rotate(pub)
		if req.Owner == "agent" {
			req.ControlToken = ""
			if policy.AuthorizeControl(local, shared, "s", req, values) == nil {
				t.Fatal("handback without manual token accepted")
			}
		}
	}
}
