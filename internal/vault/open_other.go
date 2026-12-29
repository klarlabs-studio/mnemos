//go:build !unix

package vault

import "os"

const openFlags = os.O_RDONLY
