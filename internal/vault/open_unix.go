//go:build unix

package vault

import (
	"os"
	"syscall"
)

// openFlags do not wait: a file swapped for a named pipe must fail, not hang.
const openFlags = os.O_RDONLY | syscall.O_NONBLOCK
