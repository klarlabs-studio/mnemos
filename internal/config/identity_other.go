//go:build !darwin && !linux && !windows

package config

import "syscall"

func readFileFacts(path string) (fileFacts, error) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return fileFacts{}, err
	}
	return fileFacts{device: uint64(st.Dev), number: uint64(st.Ino)}, nil //nolint:unconvert,gosec // the types differ between systems
}
