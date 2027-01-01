//go:build windows

package fsutil

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// RestrictToOwner gives dir an access list of its own, not inherited from its parent,
// that lets only the current user and the system account in, and that every file and
// folder below it inherits. Owner-only file modes mean nothing on Windows, so this is
// what keeps account logins under aiq's data folder private. A folder that already has
// a protected access list is left as it is.
func RestrictToOwner(dir string) error {
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("read access list of %s: %w", dir, err)
	}
	if control, _, err := sd.Control(); err == nil && control&windows.SE_DACL_PROTECTED != 0 {
		return nil
	}
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		return fmt.Errorf("current user: %w", err)
	}
	// P: not inherited from the parent. OICI: files and folders below inherit it.
	// FA: full access. SY: the local system account.
	sddl := fmt.Sprintf("D:P(A;OICI;FA;;;%s)(A;OICI;FA;;;SY)", user.User.Sid.String())
	owned, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := owned.DACL()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		return fmt.Errorf("set access list of %s: %w", dir, err)
	}
	return nil
}
