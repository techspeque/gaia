//go:build windows

package creds

import "io/fs"

// checkPrivate accepts fi on Windows: mode bits there do not describe who
// may read a file, and its owner is not a uid. Access to the key file is
// that of the user profile directory it is created in.
func checkPrivate(string, fs.FileInfo, string) error { return nil }
