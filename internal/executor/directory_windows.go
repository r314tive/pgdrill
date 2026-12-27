//go:build windows

package executor

import (
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
)

func requirePrivateDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("executor journal path is not a real directory: %s", path)
	}
	expected, _, _, err := privateDirectoryDescriptor()
	if err != nil {
		return err
	}
	actual, err := windows.GetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		return fmt.Errorf("read executor journal directory security descriptor: %w", err)
	}
	if actual.String() != expected.String() {
		return fmt.Errorf("executor journal directory owner or DACL is not private")
	}
	return nil
}

func protectCreatedDirectory(path string) error {
	_, owner, dacl, err := privateDirectoryDescriptor()
	if err != nil {
		return err
	}
	if err := windows.SetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|
			windows.DACL_SECURITY_INFORMATION|
			windows.PROTECTED_DACL_SECURITY_INFORMATION,
		owner,
		nil,
		dacl,
		nil,
	); err != nil {
		return fmt.Errorf("set executor journal directory security descriptor: %w", err)
	}
	return requirePrivateDirectory(path)
}

func privateDirectoryDescriptor() (*windows.SECURITY_DESCRIPTOR, *windows.SID, *windows.ACL, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read current Windows token user: %w", err)
	}
	owner := user.User.Sid
	sid := owner.String()
	aces := []string{"(A;OICI;FA;;;" + sid + ")"}
	if !strings.EqualFold(sid, "S-1-5-18") {
		aces = append(aces, "(A;OICI;FA;;;SY)")
	}
	descriptor, err := windows.SecurityDescriptorFromString(
		"O:" + sid + "D:P" + strings.Join(aces, ""),
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("build executor journal directory security descriptor: %w", err)
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read executor journal directory DACL: %w", err)
	}
	return descriptor, owner, dacl, nil
}
