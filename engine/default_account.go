package engine

import (
	"fmt"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/cfg"
	"golang.org/x/crypto/bcrypt"
)

// validateDefaultAccount checks the first account's configured identity before a fresh database
// creates it (ISSUE-275): the username must be a valid, non-reserved profile address (ISSUE-269).
func validateDefaultAccount(username, password string) error {
	if !admin.ValidUsername(username) {
		if admin.ReservedUsername(username) {
			return fmt.Errorf("TUNETRAIL_DEFAULT_USERNAME %q is a reserved word; choose another username, such as \"default\"", username)
		}
		return fmt.Errorf("TUNETRAIL_DEFAULT_USERNAME %q is not a valid profile address: use 1 to 64 lowercase letters, digits and single hyphens (for example \"default\")", username)
	}
	if !admin.ValidPassword(password) {
		return fmt.Errorf("TUNETRAIL_DEFAULT_PASSWORD must have between 8 and 72 characters")
	}
	return nil
}

// usesDefaultPassword compares a stored hash with the configured default password once at
// startup (ISSUE-275); any mismatch or empty hash means no warning.
func usesDefaultPassword(hash []byte) bool {
	return len(hash) > 0 && bcrypt.CompareHashAndPassword(hash, []byte(cfg.DefaultPassword())) == nil
}
