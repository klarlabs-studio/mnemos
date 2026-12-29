//go:build race

package vault

import "time"

// The race detector slows parsing several times; the normal build holds the
// tight limit.
const parseLimit = 2 * time.Minute
