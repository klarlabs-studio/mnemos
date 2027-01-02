package config

import (
	"fmt"
	"syscall"
)

// fileIdentity tells the file at path from another one put at the same name:
// device, file number and time of birth.
func fileIdentity(path string) (string, error) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d:%d.%d", st.Dev, st.Ino, st.Birthtimespec.Sec, st.Birthtimespec.Nsec), nil
}
