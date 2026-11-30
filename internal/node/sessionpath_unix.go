//go:build linux || darwin

package node

import (
	"fmt"
	"io/fs"
	"syscall"
)

// fileOwner returns the uid that owns the file fi describes.
func fileOwner(fi fs.FileInfo) (int, error) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("its owner cannot be read")
	}
	return int(st.Uid), nil
}
