package platform

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func wellKnown(t *testing.T, typ windows.WELL_KNOWN_SID_TYPE) *windows.SID {
	t.Helper()
	sid, err := windows.CreateWellKnownSid(typ)
	if err != nil {
		t.Fatal(err)
	}
	return sid
}

func TestCheckPrivateDescriptor(t *testing.T) {
	user, err := currentUser()
	if err != nil {
		t.Fatal(err)
	}
	u := user.String()
	users := accountName(wellKnown(t, windows.WinBuiltinUsersSid))
	for _, tc := range []struct{ name, sddl, reason string }{
		{"created", privateSDDL(user), ""},
		{"user only", "O:" + u + "D:P(A;;FA;;;" + u + ")", ""},
		{"inherited system", "O:" + u + "D:(A;;FA;;;" + u + ")(A;ID;FA;;;SY)(A;ID;FA;;;BA)", ""},
		{"deny everyone", "O:" + u + "D:P(D;;FA;;;WD)(A;;FA;;;" + u + ")", ""},
		{"creator owner", "O:" + u + "D:P(A;;FA;;;" + u + ")(A;OICIIO;FA;;;CO)", ""},
		{"empty DACL", "O:" + u + "D:P", ""},
		{"other owner", "O:SYD:P(A;;FA;;;" + u + ")", "is owned by "},
		{"NULL DACL", "O:" + u + "D:NO_ACCESS_CONTROL", "has a NULL DACL"},
		{"everyone", "O:" + u + "D:P(A;;FA;;;" + u + ")(A;;FR;;;WD)", "grants access to "},
		{"users", "O:" + u + "D:P(A;;FA;;;" + u + ")(A;;FR;;;BU)", "grants access to " + users},
		{"authenticated users", "O:" + u + "D:P(A;;FA;;;" + u + ")(A;;FR;;;AU)", "grants access to "},
		{"other user", "O:" + u + "D:P(A;;FA;;;" + u + ")(A;;FR;;;S-1-5-21-1-2-3-1001)", "grants access to S-1-5-21-1-2-3-1001"},
		{"inherited users", "O:" + u + "D:(A;;FA;;;" + u + ")(A;ID;FR;;;BU)", "grants access to " + users},
		{"inheritable users", "O:" + u + "D:P(A;;FA;;;" + u + ")(A;OICIIO;FR;;;BU)", "grants access to " + users},
	} {
		sd, err := windows.SecurityDescriptorFromString(tc.sddl)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		err = checkPrivate(sd)
		if tc.reason == "" {
			if err != nil {
				t.Errorf("%s: rejected: %v", tc.name, err)
			}
			continue
		}
		if !errors.Is(err, ErrNotPrivate) || !strings.HasPrefix(NotPrivateReason(err, ""), tc.reason) {
			t.Errorf("%s: got %v, want ErrNotPrivate %q", tc.name, err, tc.reason)
		}
	}
}

// grantUsers adds an allow ACE for BUILTIN\Users to the DACL of path.
func grantUsers(t *testing.T, path string, inheritance uint32) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	acl, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.GENERIC_READ,
		AccessMode:        windows.GRANT_ACCESS,
		Inheritance:       inheritance,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(wellKnown(t, windows.WinBuiltinUsersSid)),
		},
	}}, dacl)
	if err != nil {
		t.Fatal(err)
	}
	if err = windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
}

func checkFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	err = CheckPrivateFile(f)
	return errors.Join(err, f.Close())
}

func wantUsersRejected(t *testing.T, what string, err error) {
	t.Helper()
	want := "grants access to " + accountName(wellKnown(t, windows.WinBuiltinUsersSid))
	if !errors.Is(err, ErrNotPrivate) || NotPrivateReason(err, "") != want {
		t.Errorf("%s: got %v, want %q", what, err, want)
	}
}

func TestPrivateDirAndFile(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "a", "b", "state")
	if err := MkdirAllPrivate(dir); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(base, "a"), filepath.Join(base, "a", "b"), dir} {
		if err := CheckPrivateDir(p); err != nil {
			t.Errorf("created directory %s rejected: %v", p, err)
		}
	}
	if err := MkdirAllPrivate(dir); err != nil {
		t.Fatalf("existing directory: %v", err)
	}
	file := filepath.Join(dir, "token")
	if err := os.WriteFile(file, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkFile(file); err != nil {
		t.Fatalf("file in private directory rejected: %v", err)
	}
	if err := MkdirAllPrivate(file); err == nil {
		t.Error("MkdirAllPrivate accepted an existing file")
	}
	if err := CheckPrivateDir(file); !errors.Is(err, ErrNotPrivate) {
		t.Errorf("CheckPrivateDir on a file: %v", err)
	}
	if err := checkFile(dir); !errors.Is(err, ErrNotPrivate) {
		t.Errorf("CheckPrivateFile on a directory: %v", err)
	}
	if err := CheckPrivateDir(filepath.Join(base, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing directory: %v", err)
	}

	grantUsers(t, file, windows.NO_INHERITANCE)
	wantUsersRejected(t, "file granting Users", checkFile(file))

	// An inheritable grant on the directory is rejected, and files created
	// in it afterwards inherit the grant.
	other := filepath.Join(base, "other")
	if err := MkdirAllPrivate(other); err != nil {
		t.Fatal(err)
	}
	grantUsers(t, other, windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT)
	wantUsersRejected(t, "directory granting Users", CheckPrivateDir(other))
	child := filepath.Join(other, "token")
	if err := os.WriteFile(child, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantUsersRejected(t, "file inheriting Users", checkFile(child))
}

func TestNullDACLRejected(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := MkdirAllPrivate(dir); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "token")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A protected NULL DACL grants everyone full access.
	if err := windows.SetNamedSecurityInfo(file, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := checkFile(file); !errors.Is(err, ErrNotPrivate) || !strings.Contains(err.Error(), "NULL DACL") {
		t.Fatalf("NULL DACL: got %v", err)
	}
}

func TestOwnerAllowed(t *testing.T) {
	user, err := currentUser()
	if err != nil {
		t.Fatal(err)
	}
	admins := wellKnown(t, windows.WinBuiltinAdministratorsSid)
	system := wellKnown(t, windows.WinLocalSystemSid)
	for _, tc := range []struct {
		name       string
		owner, def *windows.SID
		want       bool
	}{
		{"user", user, user, true},
		{"user, elevated", user, admins, true},
		{"administrators, not elevated", admins, user, false},
		{"administrators, elevated", admins, admins, true},
		{"system as default owner", system, system, false},
	} {
		if got := ownerAllowed(tc.owner, user, tc.def); got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
	// checkPrivate applies the rule for this process's own token.
	def, err := defaultOwner()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("O:BAD:P(A;;FA;;;" + user.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	err = checkPrivate(sd)
	if def.Equals(admins) != (err == nil) {
		t.Fatalf("Administrators owner with default owner %s: %v", def, err)
	}
}

// For a split-token administrator, the elevated linked token is the case
// the Administrators owner rule exists for.
func TestElevatedTokenDefaultOwner(t *testing.T) {
	tok := windows.GetCurrentProcessToken()
	linked, err := tok.GetLinkedToken()
	if err != nil {
		t.Skipf("no linked token: %v", err)
	}
	defer func() {
		if err := linked.Close(); err != nil {
			t.Errorf("close linked token: %v", err)
		}
	}()
	if !linked.IsElevated() {
		t.Skip("linked token is not elevated")
	}
	def, err := tokenDefaultOwner(linked)
	if err != nil {
		t.Fatal(err)
	}
	user, err := currentUser()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("elevated default owner: %s", accountName(def))
	if !ownerAllowed(def, user, def) {
		t.Fatalf("elevated default owner %s rejected", accountName(def))
	}
}
