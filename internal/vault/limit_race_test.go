//go:build race

package vault

import "time"

// The race detector slows parsing many times and finds nothing in one
// goroutine, so these tests are smaller there. The gate runs with it.
const (
	parseLimit = 30 * time.Second
	parseSize  = MaxNoteSize / 8
	heldNotes  = 12
)
