package security

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

// BasicAuth verifies HTTP Basic credentials against a username and a bcrypt hash.
// Only the hash is held in memory; the plain password never is.
type BasicAuth struct {
	userDigest [32]byte
	hash       []byte
}

// NewBasicAuth validates the hash format up front so misconfiguration fails at startup.
func NewBasicAuth(username, bcryptHash string) (*BasicAuth, error) {
	if username == "" {
		return nil, errors.New("username is empty")
	}
	if !strings.HasPrefix(bcryptHash, "$2") {
		return nil, errors.New("password hash must be a bcrypt hash")
	}
	if _, err := bcrypt.Cost([]byte(bcryptHash)); err != nil {
		return nil, errors.New("password hash is not a valid bcrypt hash")
	}
	return &BasicAuth{userDigest: sha256.Sum256([]byte(username)), hash: []byte(bcryptHash)}, nil
}

// Check compares in constant time for the username and with bcrypt for the password.
func (b *BasicAuth) Check(username, password string) bool {
	u := sha256.Sum256([]byte(username))
	userOK := subtle.ConstantTimeCompare(u[:], b.userDigest[:]) == 1
	// Always run bcrypt so timing does not reveal whether the username matched.
	passOK := bcrypt.CompareHashAndPassword(b.hash, []byte(password)) == nil
	return userOK && passOK
}

// HashPassword creates a bcrypt hash (used by the `hash-password` subcommand).
func HashPassword(password string) (string, error) {
	if len(password) < 12 {
		return "", errors.New("password must be at least 12 characters")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	return string(h), err
}
