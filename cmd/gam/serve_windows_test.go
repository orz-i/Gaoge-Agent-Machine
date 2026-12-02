package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func TestServiceTokenFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gam")
	if err := platform.MkdirAllPrivate(dir); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "token")
	token := strings.Repeat("a", 64)
	if err := os.WriteFile(p, []byte(token+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readServiceToken(p)
	if err != nil || got != token {
		t.Fatalf("token file rejected: %v", err)
	}
	// Grant Everyone read access, as a world-readable token would be.
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + currentUserSID(t) + ")(A;;FR;;;WD)")
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err = windows.SetNamedSecurityInfo(p, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	_, err = readServiceToken(p)
	if err == nil || !strings.HasPrefix(err.Error(), "token file must be a private regular file (grants access to ") {
		t.Fatalf("public token file: got %v", err)
	}
}

func currentUserSID(t *testing.T) string {
	t.Helper()
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return u.User.Sid.String()
}
