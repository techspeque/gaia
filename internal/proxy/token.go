package proxy

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"

	"github.com/techspeque/gaia/internal/core"
)

// TokenPrefix starts every session token, so a token is recognisable in a
// leak scan and refused cheaply when malformed.
const TokenPrefix = "gaia_st_"

// tokenBytes is a token's entropy: 256 bits.
const tokenBytes = 32

// tokenLen is the length of a well-formed token.
var tokenLen = len(TokenPrefix) + base64.RawURLEncoding.EncodedLen(tokenBytes)

// NewToken returns a new session token: TokenPrefix and the unpadded
// base64url form of 32 random bytes.
func NewToken() (core.Secret, error) {
	var b [tokenBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return core.Secret{}, err
	}
	return core.NewSecret(TokenPrefix + base64.RawURLEncoding.EncodeToString(b[:])), nil
}

// WellFormed reports whether tok has a session token's form.
func WellFormed(tok string) bool {
	if len(tok) != tokenLen || !strings.HasPrefix(tok, TokenPrefix) {
		return false
	}
	_, err := base64.RawURLEncoding.Strict().DecodeString(tok[len(TokenPrefix):])
	return err == nil
}

// HashToken is the form a token is stored in: the SHA-256 of the whole
// token.
func HashToken(tok string) [32]byte { return sha256.Sum256([]byte(tok)) }
