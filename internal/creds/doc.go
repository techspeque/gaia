// Package creds holds the secret backends behind one interface (ADR-0007)
// and the built-in encrypted store.
//
// A Backend holds secrets under references; the registry in the database
// holds only the backend's name and the reference (ADR-0007 rule 1).
// Backends are compiled in and listed in Compiled (rule 3).
//
// The built-in backend seals each secret with XChaCha20-Poly1305 under a
// random data key, binding the credential id in as associated data. The
// data key is stored only wrapped, under a key from a KeySource: a key
// file by default, so the store opens by itself after a restart, or a
// passphrase through Argon2id, so the store starts locked (rule 4).
//
// This package does not import internal/store (OVERVIEW §2.3). It names
// the storage it needs as SealedStorage, which the host's store satisfies.
package creds
