package config

import (
	"fmt"

	"golang.org/x/sys/windows"
)

func readFileFacts(path string) (fileFacts, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return fileFacts{}, err
	}
	handle, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return fileFacts{}, err
	}
	defer func() { _ = windows.CloseHandle(handle) }()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return fileFacts{}, err
	}
	born := fmt.Sprintf("%d.%d", info.CreationTime.HighDateTime, info.CreationTime.LowDateTime)
	number := uint64(info.FileIndexHigh)<<32 | uint64(info.FileIndexLow)
	return fileFacts{device: uint64(info.VolumeSerialNumber), number: number, born: born}, nil
}
