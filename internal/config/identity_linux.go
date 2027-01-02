package config

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// The time of birth is asked for because a freed file number is often given to
// the next file.
func readFileFacts(path string) (fileFacts, error) {
	var st unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_INO|unix.STATX_BTIME, &st); err != nil {
		return fileFacts{}, err
	}
	facts := fileFacts{device: uint64(st.Dev_major)<<32 | uint64(st.Dev_minor), number: st.Ino}
	if st.Mask&unix.STATX_BTIME != 0 {
		facts.born = fmt.Sprintf("%d.%d", st.Btime.Sec, st.Btime.Nsec)
	}
	return facts, nil
}
