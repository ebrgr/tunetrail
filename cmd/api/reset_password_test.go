package main

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/cfg"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/db/sqlite"
	"github.com/ebrgr/tunetrail/internal/models"
	"golang.org/x/crypto/bcrypt"
)

func TestResetPasswordCommand(t *testing.T) {
	// Run the real main in a subprocess so exit status and both output streams are observable.
	if os.Getenv("TUNETRAIL_TEST_RESET_293") == "1" {
		for i, arg := range os.Args {
			if arg == "--" {
				os.Args = append([]string{"tunetrail", "reset-password"}, os.Args[i+1:]...)
				break
			}
		}
		main()
		return
	}
	dir := t.TempDir()
	getenv := func(key string) string {
		if key == cfg.CONFIG_DIR_ENV {
			return dir
		}
		return ""
	}
	if err := cfg.Load(getenv, "test"); err != nil {
		t.Fatal(err)
	}
	store, err := sqlite.New(cfg.ConfigDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	defer store.Close(ctx)
	raw, err := sql.Open("sqlite", filepath.Join(dir, "tunetrail.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	names := []string{"firstadmin", "secondadmin", "regular"}
	for i, name := range names {
		role := models.UserRoleAdmin
		if i == 2 {
			role = models.UserRoleUser
		}
		u, err := store.SaveUser(ctx, db.SaveUserOpts{Username: name, Password: "original-password", Role: role})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.SaveSession(ctx, u.ID, time.Now().Add(time.Hour), false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := raw.Exec("INSERT INTO users(username,role,password,status) VALUES('pending','user',X'','pending')"); err != nil {
		t.Fatal(err)
	}

	if _, err := raw.Exec("INSERT INTO listening_profiles(user_id,slug,display_name,created_at) SELECT id,'pending','Pending',unixepoch() FROM users WHERE username='pending'"); err != nil {
		t.Fatal(err)
	}

	snapshot := func() string {
		t.Helper()
		rows, err := raw.Query("SELECT username,hex(password),role,status,(SELECT count(*) FROM sessions WHERE user_id=users.id) FROM users ORDER BY id")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var b strings.Builder
		for rows.Next() {
			var name, hash, role, status string
			var sessions int
			if err := rows.Scan(&name, &hash, &role, &status, &sessions); err != nil {
				t.Fatal(err)
			}
			b.WriteString(name + hash + role + status + string(rune('0'+sessions)))
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	run := func(args ...string) (string, string, error) {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestResetPasswordCommand$", "--"}, args...)...)
		for _, value := range os.Environ() {
			key, _, _ := strings.Cut(value, "=")
			if !strings.HasPrefix(key, "TUNETRAIL_") && !strings.HasPrefix(key, "KOITO_") {
				cmd.Env = append(cmd.Env, value)
			}
		}
		cmd.Env = append(cmd.Env, "TUNETRAIL_TEST_RESET_293=1", cfg.CONFIG_DIR_ENV+"="+dir)
		var out, stderr bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &stderr
		err := cmd.Run()
		return out.String(), stderr.String(), err
	}
	for _, tc := range []struct {
		args    []string
		message string
	}{{nil, "username is required"}, {[]string{""}, "username is required"}, {[]string{"missing"}, "user not found"}, {[]string{"pending"}, "account is inactive"}, {[]string{"firstadmin", "extra"}, "exactly one username"}} {
		before := snapshot()
		out, stderr, err := run(tc.args...)
		if err == nil || !strings.Contains(stderr, tc.message) || strings.Contains(out, "New password:") {
			t.Fatalf("args %q: out=%q stderr=%q err=%v", tc.args, out, stderr, err)
		}
		if snapshot() != before {
			t.Fatalf("args %q changed accounts or sessions", tc.args)
		}
	}
	for targetIndex, target := range names {
		before := make(map[string]*models.User)
		for _, name := range names {
			u, err := store.GetUserByUsername(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			before[name] = u
		}
		out, stderr, err := run(strings.ToUpper(target))
		if err != nil {
			t.Fatalf("reset: %v: %s", err, stderr)
		}
		if strings.Count(out, "New password: ") != 1 {
			t.Fatalf("unexpected output %q", out)
		}
		_, password, _ := strings.Cut(out, "New password: ")
		password = strings.Fields(password)[0]
		if strings.Count(out, password) != 1 || strings.Contains(stderr, password) {
			t.Fatal("password leaked or repeated")
		}
		for _, name := range names {
			u, err := store.GetUserByUsername(ctx, name)
			if err != nil {
				t.Fatal(err)
			}
			if u.Role != before[name].Role || u.Status != before[name].Status {
				t.Fatal("role or activation changed")
			}
			if name == target {
				if bcrypt.CompareHashAndPassword(u.Password, []byte(password)) != nil {
					t.Fatal("new password invalid")
				}
			} else if !bytes.Equal(u.Password, before[name].Password) {
				t.Fatal("another password changed")
			}
			var count int
			if err := raw.QueryRow("SELECT count(*) FROM sessions WHERE user_id=?", u.ID).Scan(&count); err != nil {
				t.Fatal(err)
			}
			// Accounts not reset yet retain their sessions.
			want := 0
			for i, n := range names {
				if n == name && i > targetIndex {
					want = 1
				}
			}

			if count != want {
				t.Fatalf("%s sessions=%d want %d", name, count, want)
			}
		}
	}
}
