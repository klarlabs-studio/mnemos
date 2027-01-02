package config

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// fileIdentity tells the file at path from another one put at the same name:
// device, file number and, where the file system keeps it, time of birth. The
// number alone is often given again to the next file.
func fileIdentity(path string) (string, error) {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_INO|unix.STATX_BTIME, &st); err != nil {
		return "", err
	}
	id := fmt.Sprintf("%d.%d:%d", st.Dev_major, st.Dev_minor, st.Ino)
	if st.Mask&unix.STATX_BTIME != 0 {
		id += fmt.Sprintf(":%d.%d", st.Btime.Sec, st.Btime.Nsec)
	}
	return id, nil
}
