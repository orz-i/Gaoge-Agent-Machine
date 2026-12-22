package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// GAM-15: owner-only directories and files on Windows. Privacy means the
// owner is the current user (or BUILTIN\Administrators for an elevated
// administrator, see ownerAllowed) and no allow ACE in the DACL (inherited,
// inheritable and inherit-only ACEs included) names a principal other than
// the current user, SYSTEM or BUILTIN\Administrators. Inheritable ACEs count
// because Windows does not check traversal: files later created in a state
// directory inherit them and are reachable by path.

// currentUser is the SID of the user the process token runs as.
var currentUser = sync.OnceValues(func() (*windows.SID, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, fmt.Errorf("current user: %w", err)
	}
	return u.User.Sid.Copy()
})

// defaultOwner is the owner the process token assigns to objects it creates.
var defaultOwner = sync.OnceValues(func() (*windows.SID, error) {
	return tokenDefaultOwner(windows.GetCurrentProcessToken())
})

// tokenDefaultOwner returns the TokenOwner of tok. It is the user for a
// normal token. An elevated (UAC) administrator token defaults to
// BUILTIN\Administrators, so files an elevated shell creates, such as a token
// file written with Set-Content, are owned by that group.
func tokenDefaultOwner(tok windows.Token) (*windows.SID, error) {
	var n uint32
	err := windows.GetTokenInformation(tok, windows.TokenOwner, nil, 0, &n)
	if !errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER) {
		return nil, fmt.Errorf("default owner: %w", err)
	}
	buf := make([]byte, n)
	if err = windows.GetTokenInformation(tok, windows.TokenOwner, &buf[0], n, &n); err != nil {
		return nil, fmt.Errorf("default owner: %w", err)
	}
	return (*tokenOwner)(unsafe.Pointer(&buf[0])).Owner.Copy()
}

// tokenOwner is TOKEN_OWNER, which golang.org/x/sys/windows does not define.
type tokenOwner struct{ Owner *windows.SID }

// ownerAllowed reports whether owner may own a private object: the current
// user, or BUILTIN\Administrators when that is the token's default owner
// def (an elevated administrator). Administrators already hold access under
// the DACL rule; a non-elevated token never accepts them as owner.
func ownerAllowed(owner, user, def *windows.SID) bool {
	if owner.Equals(user) {
		return true
	}
	return owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) && owner.Equals(def)
}

// privateSDDL is a protected DACL granting full access to the current user,
// SYSTEM and Administrators, inherited by files and subdirectories.
func privateSDDL(user *windows.SID) string {
	return fmt.Sprintf("O:%sD:P(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", user, user)
}

// CreatePrivateFile sets a protected owner DACL at creation, before any
// credential bytes are written, regardless of the parent's inherited ACL.
func CreatePrivateFile(path string) (*os.File, error) {
	user, err := currentUser()
	if err != nil {
		return nil, err
	}
	sd, err := windows.SecurityDescriptorFromString(privateSDDL(user))
	if err != nil {
		return nil, err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		sa, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "create private file", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

// replacePrivateFile replaces a file in the same directory. Unlike os.Rename
// (MoveFileEx), Root.Rename uses POSIX semantics so readers that share delete
// access can keep reading the old file during replacement.
func replacePrivateFile(tmp, path string) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(root.Rename(filepath.Base(tmp), filepath.Base(path)), root.Close())
}

// openPrivateFile adds delete sharing to os.Open's read and write sharing so
// replacePrivateFile can publish a new snapshot while this one is being read.
func openPrivateFile(path string) (*os.File, error) {
	if path == "" {
		return nil, &os.PathError{Op: "open", Path: path, Err: windows.ERROR_FILE_NOT_FOUND}
	}
	name, err := windows.UTF16PtrFromString(privateReadPath(path))
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	// As with os.Open, let CheckPrivateFile reject directories on the handle.
	h, err := windows.CreateFile(name, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

// Like os.Open, support long paths even on Windows versions that require an
// extended prefix. Only absolute paths can be prefixed, including UNC paths.
func privateReadPath(path string) string {
	const longPath = windows.MAX_PATH - 12 // os.Open's threshold
	if len(path) < longPath && filepath.IsAbs(path) {
		return path
	}
	p := filepath.FromSlash(path)
	if strings.HasPrefix(p, `\\?\`) || strings.HasPrefix(p, `\??\`) {
		return path
	}
	abs, err := windows.FullPath(path)
	if err != nil || (len(path) < longPath && len(abs) < longPath) {
		return path
	}
	if strings.HasPrefix(abs, `\\.\`) {
		return abs // A device path must not acquire a UNC prefix.
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + abs[2:]
	}
	return `\\?\` + abs
}

// MkdirAllPrivate creates path and any missing parents accessible only to
// the current user. Existing directories are left unchanged.
func MkdirAllPrivate(path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	user, err := currentUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString(privateSDDL(user))
	if err != nil {
		return fmt.Errorf("private security descriptor: %w", err)
	}
	return mkdirAllPrivate(path, &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	})
}

func mkdirAllPrivate(path string, sa *windows.SecurityAttributes) error {
	if info, err := os.Lstat(path); err == nil {
		if info.IsDir() {
			return nil
		}
		return &os.PathError{Op: "mkdir", Path: path, Err: windows.ERROR_ALREADY_EXISTS}
	}
	if parent := filepath.Dir(path); parent != path {
		if err := mkdirAllPrivate(parent, sa); err != nil {
			return err
		}
	}
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	if err = windows.CreateDirectory(p, sa); err != nil {
		// Lost a race with another creator: accept an existing directory.
		if info, e := os.Lstat(path); e == nil && info.IsDir() {
			return nil
		}
		return &os.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return nil
}

// CheckPrivateDir reports ErrNotPrivate unless path is a private directory.
func CheckPrivateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return &NotPrivateError{Reason: "not a directory"}
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return &os.PathError{Op: "read security", Path: path, Err: err}
	}
	return checkPrivate(sd)
}

// CheckPrivateFile reports ErrNotPrivate unless the open file is a private
// regular file.
func CheckPrivateFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return &NotPrivateError{Reason: "not a regular file"}
	}
	conn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var sd *windows.SECURITY_DESCRIPTOR
	ctlErr := conn.Control(func(fd uintptr) {
		sd, err = windows.GetSecurityInfo(windows.Handle(fd), windows.SE_FILE_OBJECT,
			windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	})
	if err = errors.Join(ctlErr, err); err != nil {
		return &os.PathError{Op: "read security", Path: f.Name(), Err: err}
	}
	return checkPrivate(sd)
}

// checkPrivate applies the privacy rule to a security descriptor holding
// the owner and DACL.
func checkPrivate(sd *windows.SECURITY_DESCRIPTOR) error {
	user, err := currentUser()
	if err != nil {
		return err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return fmt.Errorf("read owner: %w", err)
	}
	if owner == nil {
		return &NotPrivateError{Reason: "has no owner"}
	}
	def, err := defaultOwner()
	if err != nil {
		return err
	}
	if !ownerAllowed(owner, user, def) {
		return &NotPrivateError{Reason: "is owned by " + accountName(owner) + ", not the current user"}
	}
	return checkPrivateDACL(sd, user)
}

// checkPrivateDACL checks every allow ACE, including inherited and inherit-only
// entries, after checkPrivate has verified the owner.
func checkPrivateDACL(sd *windows.SECURITY_DESCRIPTOR, user *windows.SID) error {
	dacl, _, err := sd.DACL()
	if errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND) || (err == nil && dacl == nil) {
		return &NotPrivateError{Reason: "has a NULL DACL that grants everyone access"}
	}
	if err != nil {
		return fmt.Errorf("read DACL: %w", err)
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err = windows.GetAce(dacl, i, &ace); err != nil {
			return fmt.Errorf("read ACE %d: %w", i, err)
		}
		switch ace.Header.AceType {
		case windows.ACCESS_ALLOWED_ACE_TYPE:
		case windows.ACCESS_DENIED_ACE_TYPE, accessDeniedObjectACE, accessDeniedCallbackACE, accessDeniedCallbackObjectACE:
			continue // deny ACEs never grant access
		default:
			return &NotPrivateError{Reason: fmt.Sprintf("has an unsupported ACE type %d", ace.Header.AceType)}
		}
		if ace.Mask == 0 {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !sid.Equals(user) && !allowedPrincipal(sid) {
			return &NotPrivateError{Reason: "grants access to " + accountName(sid)}
		}
	}
	return nil
}

// Deny ACE types from winnt.h not named by x/sys/windows.
const (
	accessDeniedObjectACE         = 0x6
	accessDeniedCallbackACE       = 0xA
	accessDeniedCallbackObjectACE = 0xC
)

// allowedPrincipal reports principals other than the current user that may
// hold access. CREATOR OWNER and OWNER RIGHTS resolve to the owner, which
// checkPrivate has verified (or to the creator of an inheriting child).
func allowedPrincipal(sid *windows.SID) bool {
	for _, t := range []windows.WELL_KNOWN_SID_TYPE{
		windows.WinLocalSystemSid,
		windows.WinBuiltinAdministratorsSid,
		windows.WinCreatorOwnerSid,
		windows.WinCreatorOwnerRightsSid,
	} {
		if sid.IsWellKnown(t) {
			return true
		}
	}
	return false
}

// accountName returns DOMAIN\name for sid, or the SID string when it cannot
// be resolved (for example a deleted account).
func accountName(sid *windows.SID) string {
	account, domain, _, err := sid.LookupAccount("")
	switch {
	case err != nil:
		return sid.String()
	case domain == "":
		return account
	}
	return domain + `\` + account
}
