package config

import "fmt"

// fileFacts is what a system says about which file lies at a path.
type fileFacts struct {
	device, number uint64
	// born is the time of birth, empty where the system keeps none.
	born string
}

// statFile asks the system. Tests put a stand-in here.
var statFile = readFileFacts

// fileIdentity tells the file at path from another one put at the same name: by
// its number and time of birth. The device is left out, because some file
// systems (btrfs, NFS, overlay mounts) give it another number after a restart.
func fileIdentity(path string) (string, error) {
	facts, err := statFile(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%s", facts.number, facts.born), nil
}
