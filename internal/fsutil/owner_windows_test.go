package fsutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// The folder ends up with a protected access list naming only this user and the system
// account, which a file created inside inherits; a second call changes nothing.
func TestRestrictToOwner(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "aiq")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := RestrictToOwner(dir); err != nil {
			t.Fatal(err)
		}
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	// An access list read back as text names some accounts by two letters: LA for the
	// built-in Administrator. Take the name from a list written for this user.
	mine, err := windows.SecurityDescriptorFromString("D:(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		t.Fatal(err)
	}
	me := strings.TrimSuffix(strings.TrimPrefix(mine.String(), "D:(A;;FA;;;"), ")")
	check := func(path string, wantProtected bool) {
		t.Helper()
		sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			t.Fatal(err)
		}
		control, _, _ := sd.Control()
		if got := control&windows.SE_DACL_PROTECTED != 0; got != wantProtected {
			t.Errorf("%s: protected %v, want %v", path, got, wantProtected)
		}
		text := sd.String()
		for _, part := range strings.Split(strings.TrimPrefix(text, "D:"), "(") {
			part = strings.TrimSuffix(part, ")")
			if part == "" || strings.HasPrefix(part, "P") || strings.HasPrefix(part, "AI") {
				continue
			}
			if !strings.HasSuffix(part, ";"+me) && !strings.HasSuffix(part, ";SY") {
				t.Errorf("%s: unexpected entry (%s) in %s", path, part, text)
			}
		}
	}
	check(dir, true)
	file := filepath.Join(dir, "credential.json")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	check(file, false)
}
