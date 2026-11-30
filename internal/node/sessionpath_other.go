//go:build !(linux || darwin)

package node

import (
	"errors"
	"io/fs"
)

// fileOwner cannot read an owner here: the node does not run on this
// platform, so no directory is ever added.
func fileOwner(fs.FileInfo) (int, error) {
	return 0, errors.New("its owner cannot be read on this platform")
}
