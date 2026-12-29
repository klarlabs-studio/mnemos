//go:build !race

package vault

import "time"

// Wide enough for a busy machine; a shape whose time grows with the square of
// the note takes far longer.
const (
	parseLimit = 20 * time.Second
	parseSize  = MaxNoteSize
	heldNotes  = 30 // of 1 MiB each
)
