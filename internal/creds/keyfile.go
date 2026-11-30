package creds

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/techspeque/gaia/internal/core"
)

// KeyFile is the default key source: keySize random bytes in a file the
// daemon's user owns, at mode 0600, in a directory at mode 0700, outside
// the host state directory (ADR-0007 rule 4; OVERVIEW §8), so a backup of
// the state directory alone opens no credential.
//
// NewKEK uses the file, creating it when it is missing. KEK uses the file
// and never creates it: a store sealed under a key file that is gone
// reports ErrNoKey. Either refuses, with ErrKeyFile, a file or directory
// that grants any permission to group or others, one not owned by the
// daemon's user, a file that is not a regular file of keySize bytes, and
// a file inside StateDir. On Windows mode bits do not describe access and
// the owner is not a uid, so those two checks are skipped there and access
// is that of the user profile directory the file lies in.
type KeyFile struct {
	Path     string // the key file
	StateDir string // the host state directory, which must not contain Path
}

// DefaultKeyFilePath is <user configuration directory>/gaia/store.key.
func DefaultKeyFilePath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "gaia", "store.key"), nil
}

// Source returns SourceKeyFile.
func (KeyFile) Source() string { return SourceKeyFile }

// NewKEK returns the key in the file, creating the file first when it is
// missing. A key file has no parameters.
func (k KeyFile) NewKEK() ([]byte, []byte, error) {
	if err := k.checkPlace(); err != nil {
		return nil, nil, err
	}
	key, err := k.read()
	if errors.Is(err, ErrNoKey) {
		key, err = k.create()
	}
	if err != nil {
		return nil, nil, err
	}
	return key, nil, nil
}

// KEK returns the key in the file. A missing file is ErrNoKey.
func (k KeyFile) KEK([]byte) ([]byte, error) {
	if err := k.checkPlace(); err != nil {
		return nil, err
	}
	return k.read()
}

// Check reports, changing nothing, whether NewKEK could use the key file:
// the place, directory and, when the file exists, file checks of NewKEK.
// A missing directory or file is not an error, as NewKEK creates them.
// The key read is wiped.
func (k KeyFile) Check() error {
	if err := k.checkPlace(); err != nil {
		return err
	}
	key, err := k.read()
	clear(key)
	if errors.Is(err, ErrNoKey) {
		return nil
	}
	return err
}

// checkPlace refuses a key file path that is empty, relative, or inside
// the state directory, symlinks resolved as far as the paths exist.
func (k KeyFile) checkPlace() error {
	if k.Path == "" || !filepath.IsAbs(k.Path) {
		return newError(ErrKeyFile, "the key file path must be absolute", "path", k.Path)
	}
	if k.StateDir == "" {
		return core.NewError(core.CodeInvalidArgument, "the key file check needs the state directory")
	}
	state, err := filepath.Abs(k.StateDir)
	if err != nil {
		return err
	}
	for _, pair := range [][2]string{
		{filepath.Clean(k.Path), state},
		{resolve(k.Path), resolve(state)},
	} {
		if within(pair[0], pair[1]) {
			return newError(ErrKeyFile,
				fmt.Sprintf("the key file %s is inside the state directory %s: keep it apart so a backup of one does not open the other", k.Path, k.StateDir),
				"path", k.Path)
		}
	}
	return nil
}

// resolve returns p with symlinks resolved in its longest existing prefix.
func resolve(p string) string {
	p = filepath.Clean(p)
	var rest []string
	for {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(append([]string{r}, rest...)...)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(append([]string{p}, rest...)...)
		}
		rest = append([]string{filepath.Base(p)}, rest...)
		p = parent
	}
}

// within reports whether path is dir or below it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// read reads and checks the key file.
func (k KeyFile) read() ([]byte, error) {
	if err := k.checkDir(); err != nil {
		return nil, err
	}
	li, err := os.Lstat(k.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, newError(ErrNoKey, fmt.Sprintf("the key file %s does not exist", k.Path), "path", k.Path)
	}
	if err != nil {
		return nil, err
	}
	if !li.Mode().IsRegular() {
		return nil, newError(ErrKeyFile, fmt.Sprintf("the key file %s is not a regular file", k.Path), "path", k.Path)
	}
	f, err := os.Open(k.Path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	// The opened file is checked too, in case the path changed after Lstat.
	if !fi.Mode().IsRegular() || !os.SameFile(li, fi) {
		return nil, newError(ErrKeyFile, fmt.Sprintf("the key file %s changed while it was opened", k.Path), "path", k.Path)
	}
	if err := checkPrivate(k.Path, fi, "key file"); err != nil {
		return nil, err
	}
	if fi.Size() != keySize {
		return nil, newError(ErrKeyFile, fmt.Sprintf("the key file %s is %d bytes, want %d", k.Path, fi.Size(), keySize), "path", k.Path)
	}
	key := make([]byte, keySize)
	if _, err := io.ReadFull(f, key); err != nil {
		return nil, err
	}
	return key, nil
}

// create writes a new key file at mode 0600, in a directory created at
// mode 0700 when missing. An existing file is never replaced.
func (k KeyFile) create() ([]byte, error) {
	if err := os.MkdirAll(filepath.Dir(k.Path), 0o700); err != nil {
		return nil, err
	}
	if err := k.checkDir(); err != nil {
		return nil, err
	}
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(k.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return k.read() // created meanwhile: use that one
	}
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(key); err != nil {
		_ = f.Close()
		_ = os.Remove(k.Path)
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(k.Path)
		return nil, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(k.Path)
		return nil, err
	}
	// The umask may only narrow 0600; read back through every check.
	return k.read()
}

// checkDir refuses a key file directory that is not a directory, grants
// group or others any permission, or is owned by another user.
func (k KeyFile) checkDir() error {
	dir := filepath.Dir(k.Path)
	fi, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return newError(ErrNoKey, fmt.Sprintf("the key file directory %s does not exist", dir), "path", k.Path)
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return newError(ErrKeyFile, fmt.Sprintf("%s is not a directory", dir), "path", k.Path)
	}
	return checkPrivate(dir, fi, "key file directory")
}
