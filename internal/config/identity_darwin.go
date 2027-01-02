package config

import (
	"fmt"
	"syscall"
)

func readFileFacts(path string) (fileFacts, error) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return fileFacts{}, err
	}
	born := fmt.Sprintf("%d.%d", st.Birthtimespec.Sec, st.Birthtimespec.Nsec)
	return fileFacts{device: uint64(st.Dev), number: st.Ino, born: born}, nil //nolint:gosec // G115: a device number, never compared
}
