// Package testhome gives a test a home folder of its own. Only tests import it.
package testhome

import "testing"

// Set makes dir the home folder for the rest of the test, on every system: Go
// reads HOME on most, USERPROFILE on Windows.
func Set(tb testing.TB, dir string) {
	tb.Helper()
	tb.Setenv("HOME", dir)
	tb.Setenv("USERPROFILE", dir)
}
