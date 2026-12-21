package localmcp

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func protectRuntimeFile(file *os.File) error {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(file.Name(), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

func privateRuntimeFile(info os.FileInfo) error {
	if !info.Mode().IsRegular() {
		return errors.New("MCP runtime file must be a regular file")
	}
	return nil
}
