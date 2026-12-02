package machine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsFileIdentity(t *testing.T) {
	base := t.TempDir()
	a, b := filepath.Join(base, "a"), filepath.Join(base, "b")
	for _, p := range []string{a, b} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	first, err := workspaceIdentity(a)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := workspaceIdentity(a); err != nil || again != first {
		t.Fatalf("identity not stable: %q %q %v", first, again, err)
	}
	idA, err := fileIdentity(a, nil)
	if err != nil {
		t.Fatal(err)
	}
	idB, err := fileIdentity(b, nil)
	if err != nil {
		t.Fatal(err)
	}
	if idA == idB {
		t.Fatalf("distinct directories share identity %q", idA)
	}
	// Replacing the directory at the same path changes its identity.
	if err = os.Rename(a, filepath.Join(base, "old")); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(a, 0o700); err != nil {
		t.Fatal(err)
	}
	if replaced, err := fileIdentity(a, nil); err != nil || replaced == idA {
		t.Fatalf("replaced directory: %q (was %q) %v", replaced, idA, err)
	}
	if moved, err := fileIdentity(filepath.Join(base, "old"), nil); err != nil || moved != idA {
		t.Fatalf("renamed directory: %q (was %q) %v", moved, idA, err)
	}
}

func TestWindowsOperationStateDir(t *testing.T) {
	ws := t.TempDir()
	state := filepath.Join(t.TempDir(), "nested", "state")
	if _, err := OpenOperations(OperationConfig{Workspace: ws, StateDir: state}); err != nil {
		t.Fatalf("fresh state directory: %v", err)
	}
	// Grant BUILTIN\Users read access; OpenOperations must refuse the
	// directory and say why.
	users, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.GetNamedSecurityInfo(state, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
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
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_WELL_KNOWN_GROUP,
			TrusteeValue: windows.TrusteeValueFromSID(users),
		},
	}}, dacl)
	if err != nil {
		t.Fatal(err)
	}
	if err = windows.SetNamedSecurityInfo(state, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	_, err = OpenOperations(OperationConfig{Workspace: ws, StateDir: state})
	if err == nil || !strings.HasPrefix(err.Error(), "operation state directory must be private (grants access to ") || strings.Contains(err.Error(), "0700") {
		t.Fatalf("state directory granting Users: got %v", err)
	}
}
