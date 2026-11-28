//go:build !windows

package creds

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// checkPrivate refuses fi when it grants group or others any permission
// or is not owned by the daemon's user.
func checkPrivate(path string, fi fs.FileInfo, what string) error {
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return newError(ErrKeyFile,
			fmt.Sprintf("the %s %s has mode %04o: group and others must have no access (chmod go-rwx)", what, path, perm),
			"path", path)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return newError(ErrKeyFile, fmt.Sprintf("the owner of the %s %s cannot be read", what, path), "path", path)
	}
	if uid := os.Getuid(); st.Uid != uint32(uid) {
		return newError(ErrKeyFile,
			fmt.Sprintf("the %s %s is owned by uid %d, not the daemon's user (uid %d)", what, path, st.Uid, uid),
			"path", path)
	}
	return nil
}
