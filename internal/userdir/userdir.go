// Package userdir finds the person's own folders. A path under an empty or
// relative folder would end in whatever folder the run happens to be in, which
// can be anyone's.
package userdir

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrNone says that the person has no such folder.
var ErrNone = errors.New("no folder of yours to put it in")

// Path joins elem under the folder the variable env names, or else under
// underHome in the home folder. A folder that is not absolute counts as none.
func Path(env string, underHome []string, elem ...string) (string, error) {
	base := os.Getenv(env)
	if !filepath.IsAbs(base) {
		home, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(home) {
			return "", fmt.Errorf("%w: neither %s nor HOME names an absolute one", ErrNone, env)
		}
		base = filepath.Join(append([]string{home}, underHome...)...)
	}
	return filepath.Join(append([]string{base}, elem...)...), nil
}
