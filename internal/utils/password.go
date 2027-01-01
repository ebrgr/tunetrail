// This file is the single place that hashes account passwords. It lives with the technical
// helpers so that the storage adapter gains no new dependency.

package utils

import (
	"fmt"
	"sync"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// passwordCost is the bcrypt work factor. Only UseMinimumPasswordCostForTests changes it.
var passwordCost = bcrypt.DefaultCost

// dummyPasswordHash is compared when a login has no active account, so that it costs as much as a real one.
// It is built on first use, not when the program loads: the container healthcheck starts this binary
// every 30 seconds and never signs in (#156).
var dummyPasswordHash = sync.OnceValue(mustDummyPasswordHash)

// HashPassword derives the stored form of an account password at the current cost.
func HashPassword(password []byte) ([]byte, error) {
	return bcrypt.GenerateFromPassword(password, passwordCost)
}

// DummyPasswordHash returns a hash at the same cost as stored credentials that matches no account.
// The server calls it once before it accepts requests, so that no login pays for building it.
func DummyPasswordHash() []byte {
	return dummyPasswordHash()
}

// UseMinimumPasswordCostForTests makes hashing cheap in test binaries, where bcrypt under the race
// detector dominated the running time. It panics anywhere else, and no configuration reaches it.
// Call it from an init function of a test file, before any password is hashed.
func UseMinimumPasswordCostForTests() {
	if !testing.Testing() {
		panic("utils: the minimum password cost is reserved for tests")
	}
	passwordCost = bcrypt.MinCost
	dummyPasswordHash = sync.OnceValue(mustDummyPasswordHash)
}

// mustDummyPasswordHash builds the comparison hash; bcrypt only fails here on an invalid cost.
func mustDummyPasswordHash() []byte {
	hash, err := HashPassword([]byte("tunetrail-invalid-login"))
	if err != nil {
		panic(fmt.Errorf("initialize login hash: %w", err))
	}
	return hash
}
