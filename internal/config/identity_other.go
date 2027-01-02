//go:build !darwin && !linux && !windows

package config

import (
	"fmt"
	"syscall"
)

// fileIdentity tells the file at path from another one put at the same name:
// device and file number.
func fileIdentity(path string) (string, error) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino), nil
}
