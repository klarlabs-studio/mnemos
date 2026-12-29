//go:build !race

package vault

import "time"

const parseLimit = 5 * time.Second
