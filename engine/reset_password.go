package engine

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/utils"
)

func ResetPassword(getenv func(string) string, w io.Writer, version string, args ...string) error {
	// Validate before loading configuration or opening the database.
	if len(args) == 0 || (len(args) == 1 && strings.TrimSpace(args[0]) == "") {
		return errors.New("reset-password: username is required; usage: tunetrail reset-password <username>")
	}
	if len(args) != 1 {
		return errors.New("reset-password: expected exactly one username; usage: tunetrail reset-password <username>")
	}
	// initLogger still validates the configuration; the command output goes to w.
	_, ctx, err := initLogger(getenv, version, w)
	if err != nil {
		return fmt.Errorf("ResetPassword: %w", err)
	}

	// Reset only a previously existing, safely selected database, in the configured folder (#158).
	store, err := sqlite.NewExisting(cfg.ConfigDir())
	if err != nil {
		return fmt.Errorf("ResetPassword: %w", err)
	}
	defer store.Close(ctx)

	user, err := store.GetUserByUsername(ctx, args[0])
	if err != nil {
		return fmt.Errorf("ResetPassword: failed to get user: %w", err)
	}
	if user == nil {
		return errors.New("ResetPassword: user not found")
	}

	// Pending accounts cannot hold a password under the existing schema.
	if user.Status != "active" {
		return errors.New("ResetPassword: account is inactive; use account activation instead")
	}

	newPassword, err := utils.GenerateRandomString(16)
	if err != nil {
		return fmt.Errorf("ResetPassword: failed to generate password: %w", err)
	}

	if err := store.ResetUserPassword(ctx, user.ID, newPassword); err != nil {
		return fmt.Errorf("ResetPassword: failed to update password: %w", err)
	}

	// The new password goes to the command output, never through the logger,
	// so it is shown regardless of the configured log level and never lands in logs.
	_, err = fmt.Fprintf(w, "Password for '%s' has been reset. New password: %s\n", user.Username, newPassword)
	if err != nil {
		return fmt.Errorf("ResetPassword: write output: %w", err)
	}
	return nil
}
