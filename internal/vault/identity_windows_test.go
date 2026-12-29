//go:build windows

package vault

import "testing"

// A move to a path no scan can write would lose the note's identity.
func TestAPathWithADriveIsNotInsideTheVault(t *testing.T) {
	for _, typed := range []string{`C:\x\a.md`, `C:a.md`, `\\host\share\a.md`} {
		if _, err := vaultPath(typed); err == nil {
			t.Errorf("%q was accepted", typed)
		}
	}
}
