//go:build !windows

package creds

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func TestKeyFileCreated(t *testing.T) {
	kf := keyFile(t)
	k1, params, err := kf.NewKEK()
	if err != nil {
		t.Fatal(err)
	}
	if len(k1) != keySize || params != nil {
		t.Fatalf("key %d bytes, params %q", len(k1), params)
	}
	if m := mode(t, kf.Path); m != 0o600 {
		t.Errorf("key file mode %04o, want 0600", m)
	}
	if m := mode(t, filepath.Dir(kf.Path)); m != 0o700 {
		t.Errorf("key file directory mode %04o, want 0700", m)
	}
	k2, err := kf.KEK(nil)
	if err != nil || string(k1) != string(k2) {
		t.Fatalf("KEK reads another key: %v", err)
	}
	k3, _, err := kf.NewKEK()
	if err != nil || string(k1) != string(k3) {
		t.Fatalf("NewKEK replaced an existing key file: %v", err)
	}
}

func TestKeyFileMissing(t *testing.T) {
	kf := keyFile(t)
	if _, err := kf.KEK(nil); !errors.Is(err, ErrNoKey) {
		t.Fatalf("no directory: %v, want ErrNoKey", err)
	}
	if err := os.MkdirAll(filepath.Dir(kf.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := kf.KEK(nil); !errors.Is(err, ErrNoKey) {
		t.Fatalf("no file: %v, want ErrNoKey", err)
	}
	if _, err := os.Stat(kf.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("KEK created a key file")
	}

	// A store sealed under a key file that is then removed: ErrNoKey, still
	// locked, and the file is not made again.
	ctx := context.Background()
	st := newMem()
	b, _ := unlocked(t, st, kf)
	if _, err := b.Put(ctx, credID(1), sk("sk-gone")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(kf.Path); err != nil {
		t.Fatal(err)
	}
	b2, _ := OpenBuiltin(st, &recorder{})
	if err := b2.Unlock(ctx, kf); !errors.Is(err, ErrNoKey) {
		t.Fatalf("Unlock without the key file: %v, want ErrNoKey", err)
	}
	if !b2.Locked() {
		t.Fatal("unlocked without a key")
	}
	if _, err := b2.Get(ctx, credID(1).String()); !errors.Is(err, ErrLocked) {
		t.Fatalf("Get: %v, want ErrLocked", err)
	}
	if _, err := os.Stat(kf.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Unlock re-created the key file")
	}
}

func TestKeyFileRefused(t *testing.T) {
	prepared := func(t *testing.T) KeyFile {
		kf := keyFile(t)
		if _, _, err := kf.NewKEK(); err != nil {
			t.Fatal(err)
		}
		return kf
	}
	cases := map[string]func(t *testing.T) KeyFile{
		"file 0640": func(t *testing.T) KeyFile {
			kf := prepared(t)
			must(t, os.Chmod(kf.Path, 0o640))
			return kf
		},
		"file 0604": func(t *testing.T) KeyFile {
			kf := prepared(t)
			must(t, os.Chmod(kf.Path, 0o604))
			return kf
		},
		"directory 0750": func(t *testing.T) KeyFile {
			kf := prepared(t)
			must(t, os.Chmod(filepath.Dir(kf.Path), 0o750))
			return kf
		},
		"wrong size": func(t *testing.T) KeyFile {
			kf := prepared(t)
			must(t, os.WriteFile(kf.Path, []byte("short"), 0o600))
			return kf
		},
		"a directory": func(t *testing.T) KeyFile {
			kf := keyFile(t)
			must(t, os.MkdirAll(kf.Path, 0o700))
			return kf
		},
		"a symlink": func(t *testing.T) KeyFile {
			kf := prepared(t)
			link := filepath.Join(filepath.Dir(kf.Path), "link.key")
			must(t, os.Symlink(kf.Path, link))
			kf.Path = link
			return kf
		},
		"relative path": func(t *testing.T) KeyFile {
			return KeyFile{Path: "store.key", StateDir: t.TempDir()}
		},
		"inside the state directory": func(t *testing.T) KeyFile {
			state := t.TempDir()
			return KeyFile{Path: filepath.Join(state, "keys", "store.key"), StateDir: state}
		},
		"the state directory through a symlink": func(t *testing.T) KeyFile {
			base := t.TempDir()
			state := filepath.Join(base, "state")
			must(t, os.MkdirAll(state, 0o700))
			alias := filepath.Join(base, "alias")
			must(t, os.Symlink(state, alias))
			return KeyFile{Path: filepath.Join(alias, "store.key"), StateDir: state}
		},
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			kf := mk(t)
			if _, err := kf.KEK(nil); !errors.Is(err, ErrKeyFile) {
				t.Errorf("KEK: %v, want ErrKeyFile", err)
			}
			if err := kf.Check(); !errors.Is(err, ErrKeyFile) {
				t.Errorf("Check: %v, want ErrKeyFile", err)
			}
			if _, _, err := kf.NewKEK(); !errors.Is(err, ErrKeyFile) {
				t.Errorf("NewKEK: %v, want ErrKeyFile", err)
			}
		})
	}
	// Nothing was created inside the state directory.
	state := t.TempDir()
	kf := KeyFile{Path: filepath.Join(state, "store.key"), StateDir: state}
	_, _, _ = kf.NewKEK()
	if _, err := os.Stat(kf.Path); !errors.Is(err, os.ErrNotExist) {
		t.Error("a key file was created inside the state directory")
	}
}

// TestKeyFileCheck: Check passes where NewKEK would create what is
// missing, refuses an existing directory with group access before any key
// file is in it, and creates nothing.
func TestKeyFileCheck(t *testing.T) {
	kf := keyFile(t)
	if err := kf.Check(); err != nil {
		t.Fatalf("no directory: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(kf.Path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Check created the key file directory")
	}
	must(t, os.MkdirAll(filepath.Dir(kf.Path), 0o700))
	must(t, os.Chmod(filepath.Dir(kf.Path), 0o775))
	if err := kf.Check(); !errors.Is(err, ErrKeyFile) {
		t.Fatalf("directory 0775, no file: %v, want ErrKeyFile", err)
	}
	must(t, os.Chmod(filepath.Dir(kf.Path), 0o700))
	if err := kf.Check(); err != nil {
		t.Fatalf("no file: %v", err)
	}
	if _, err := os.Stat(kf.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Check created the key file")
	}
	if _, _, err := kf.NewKEK(); err != nil {
		t.Fatal(err)
	}
	if err := kf.Check(); err != nil {
		t.Fatalf("good key file: %v", err)
	}
}

func TestDefaultKeyFilePath(t *testing.T) {
	p, err := DefaultKeyFilePath()
	if err != nil {
		t.Skip(err)
	}
	if filepath.Base(p) != "store.key" || filepath.Base(filepath.Dir(p)) != "gaia" || !filepath.IsAbs(p) {
		t.Errorf("DefaultKeyFilePath = %s", p)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
