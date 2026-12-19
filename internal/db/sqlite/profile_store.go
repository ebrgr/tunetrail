package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
	sqlite3 "modernc.org/sqlite"
)

const profileColumns = "id, slug, display_name, avatar_image_id, avatar_icon, avatar_color, created_at, user_id, require_login, home_hidden"

// scanProfile includes canonical ownership without exposing it in public serialization.
func scanProfile(row interface{ Scan(...any) error }, keyID ...*int64) (*models.ListeningProfile, error) {
	p := new(models.ListeningProfile)
	fields := []any{&p.ID, &p.Slug, &p.DisplayName, &p.AvatarImageID, &p.AvatarIcon, &p.AvatarColor, &p.CreatedAt, &p.UserID, &p.RequireLogin, &p.HomeHidden}
	if len(keyID) != 0 {
		fields = append(fields, keyID[0])
	}
	err := row.Scan(fields...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, db.ErrNotFound
	}
	return p, err
}
func (s *Sqlite) ListListeningProfiles(ctx context.Context) ([]models.ListeningProfile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+profileColumns+` FROM listening_profiles ORDER BY display_name,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	profiles := make([]models.ListeningProfile, 0)
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, *p)
	}
	return profiles, rows.Err()
}
func (s *Sqlite) GetListeningProfile(ctx context.Context, slug string) (*models.ListeningProfile, error) {
	return scanProfile(s.db.QueryRowContext(ctx, `SELECT `+profileColumns+` FROM listening_profiles WHERE slug=?`, slug))
}

// SearchListeningProfiles matches slugs case-insensitively for the ListenBrainz
// user directory. LIKE wildcards in the term are escaped so "%" and "_" match
// themselves; the result keeps a stable slug order and never exceeds limit.
func (s *Sqlite) SearchListeningProfiles(ctx context.Context, term string, limit int) ([]models.ListeningProfile, error) {
	pattern := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(term)
	rows, err := s.db.QueryContext(ctx, `SELECT `+profileColumns+` FROM listening_profiles WHERE slug LIKE ? ESCAPE '\' ORDER BY slug,id LIMIT ?`, "%"+pattern+"%", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	profiles := make([]models.ListeningProfile, 0)
	for rows.Next() {
		p, err := scanProfile(rows)
		if err != nil {
			return nil, err
		}
		profiles = append(profiles, *p)
	}
	return profiles, rows.Err()
}
func (s *Sqlite) GetListeningProfileByID(ctx context.Context, id int32) (*models.ListeningProfile, error) {
	return scanProfile(s.db.QueryRowContext(ctx, `SELECT `+profileColumns+` FROM listening_profiles WHERE id=?`, id))
}

// GetProfileByAPIKey resolves the ingestion destination, never an authenticated actor.
func (s *Sqlite) GetProfileByAPIKey(ctx context.Context, key string) (*models.ListeningProfile, error) {
	var keyID int64
	p, err := scanProfile(s.db.QueryRowContext(ctx, `SELECT p.id,p.slug,p.display_name,p.avatar_image_id,p.avatar_icon,p.avatar_color,p.created_at,p.user_id,p.require_login,p.home_hidden,k.id FROM listening_profiles p JOIN api_keys k ON k.profile_id=p.id WHERE k.key=?`, key), &keyID)
	if err == nil {
		p.IngestionKeyID = keyID
	}
	return p, err
}

var profileSlugPattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// UpdateListeningProfile distinguishes duplicate identity from infrastructure failures.
// A slug is also the owner's username (ISSUE-269): both change in one transaction. A nil slug
// changes neither, so an account whose names still differ is never converted by another edit.
func (s *Sqlite) UpdateListeningProfile(ctx context.Context, id int32, displayName string, slug *string, requireLogin *bool) error {
	if !validDisplayName(displayName) || (slug != nil && !validSlug(*slug)) {
		return db.ErrInvalidInput
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Leave visibility untouched when older callers update only the identity.
	var owner int64
	err = tx.QueryRowContext(ctx, `UPDATE listening_profiles SET display_name=?,slug=COALESCE(?,slug),require_login=COALESCE(?,require_login) WHERE id=? RETURNING user_id`, displayName, slug, requireLogin, id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return db.ErrNotFound
	}
	if err != nil {
		return profileConstraint(err)
	}
	if slug != nil {
		if _, err = tx.ExecContext(ctx, `UPDATE users SET username=? WHERE id=?`, *slug, owner); err != nil {
			return profileConstraint(err)
		}
	}
	return tx.Commit()
}
func (s *Sqlite) GetApiKeysByProfileID(ctx context.Context, id int32) ([]models.ApiKey, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,key,COALESCE(user_id,0),profile_id,label,created_at FROM api_keys WHERE profile_id=? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := make([]models.ApiKey, 0)
	for rows.Next() {
		var k models.ApiKey
		var created int64
		if err := rows.Scan(&k.ID, &k.Key, &k.UserID, &k.ProfileID, &k.Label, &created); err != nil {
			return nil, err
		}
		k.CreatedAt = time.Unix(created, 0).UTC()
		keys = append(keys, k)
	}
	return keys, rows.Err()
}
func (s *Sqlite) DeleteProfileApiKey(ctx context.Context, id, profileID int32) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM api_keys WHERE id=? AND profile_id=?`, id, profileID)
	return affectedProfileRow(result, err)
}
func (s *Sqlite) UpdateProfileApiKeyLabel(ctx context.Context, id, profileID int32, label string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE api_keys SET label=? WHERE id=? AND profile_id=?`, label, id, profileID)
	return affectedProfileRow(result, err)
}
func affectedProfileRow(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return db.ErrNotFound
	}
	return err
}
func (s *Sqlite) GetProfileRelay(ctx context.Context, id int32) (string, string, error) {
	var url, token string
	err := s.db.QueryRowContext(ctx, `SELECT url,token FROM relay_destinations WHERE profile_id=? AND url IS NOT NULL`, id).Scan(&url, &token)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return url, token, err
}

// relayRestarts is true when a save starts a configuration: the endpoint identity or the token changed.
// A profile without a relay has a NULL token, which differs from every saved one. Unqualified columns
// hold the values from before the save.
const relayRestarts = `(tt_relay_canonical(url) IS NOT tt_relay_canonical(excluded.url) OR token IS NOT excluded.token)`

// relayTurnsOn is true when a save also leaves a state that needed the user: turned off, or paused
// without a deadline. A pause with a deadline is the destination's wait and survives the save.
const relayTurnsOn = `(pause_class IS NOT NULL AND paused_until IS NULL)`

// relayDisabled marks a relay turned off by the user, together with awaiting_approval=1 (ISSUE-268).
// The admission trigger and every delivery query already skip that flag, so no listen is queued or sent.
const relayDisabled = "disabled"

// saveProfileRelay writes the endpoint and moves the queue state in one statement (ISSUE-205).
// Saving turns the relay on (ISSUE-268). A configuration that restarts loses its pause and backoff
// and fences earlier snapshots. Replacing a configured relay also starts a new generation with an empty queue
// count; a first relay keeps both. A running lease is never touched. A new row starts at
// configuration version 2, as if the state had been created and then configured.
const saveProfileRelay = `INSERT INTO relay_destinations(profile_id,url,token,awaiting_approval,config_version) VALUES(?,?,?,0,2)
	ON CONFLICT(profile_id) DO UPDATE SET url=excluded.url,token=excluded.token,
		generation=generation+(url IS NOT NULL AND ` + relayRestarts + `),
		open_count=iif(url IS NOT NULL AND ` + relayRestarts + `,0,open_count),
		config_version=config_version+(` + relayRestarts + ` OR ` + relayTurnsOn + `),
		awaiting_approval=0,
		pause_class=iif(` + relayRestarts + ` OR ` + relayTurnsOn + `,NULL,pause_class),
		paused_until=iif(` + relayRestarts + `,NULL,paused_until),
		backoff_count=iif(` + relayRestarts + ` OR ` + relayTurnsOn + `,0,backoff_count)`

// removeProfileRelay forgets the endpoint and token but keeps the queue state, so that queued items and
// claims of the removed relay stay fenced. Removing an absent relay changes nothing.
const removeProfileRelay = `UPDATE relay_destinations SET url=NULL,token=NULL,generation=generation+1,
	config_version=config_version+1,open_count=0,awaiting_approval=0,pause_class=NULL,paused_until=NULL,backoff_count=0
	WHERE profile_id=? AND url IS NOT NULL`

// disableProfileRelay keeps the endpoint and token, and fences the queue exactly like a removal: what
// was waiting is not sent later (ISSUE-268). Turning off a relay that is already off changes nothing.
const disableProfileRelay = `UPDATE relay_destinations SET awaiting_approval=1,pause_class='` + relayDisabled + `',paused_until=NULL,
	generation=generation+1,config_version=config_version+1,open_count=0,backoff_count=0
	WHERE profile_id=? AND url IS NOT NULL AND pause_class IS NOT '` + relayDisabled + `'`

// DisableProfileRelay turns the relay off and keeps its configuration (ISSUE-268).
func (s *Sqlite) DisableProfileRelay(ctx context.Context, id int32) error {
	_, err := s.db.ExecContext(ctx, disableProfileRelay, id)
	return err
}

// SetProfileRelay saves and turns on the relay, or removes it when both values are empty.
func (s *Sqlite) SetProfileRelay(ctx context.Context, id int32, url, token string) error {
	if url == "" && token == "" {
		_, err := s.db.ExecContext(ctx, removeProfileRelay, id)
		return err
	}
	if canonical, _, err := canonicalRelay(url); err == nil {
		url = canonical
	}
	_, err := s.db.ExecContext(ctx, saveProfileRelay, id, url, token)
	return err
}

func validDisplayName(name string) bool {
	return strings.TrimSpace(name) != "" && len(name) <= 200
}

// validSlug is the stored format of a profile address, which is also its owner's username (ISSUE-269).
func validSlug(slug string) bool {
	return slug != "assets" && len(slug) <= 64 && profileSlugPattern.MatchString(slug)
}

func validProfileIdentity(name, slug string) bool { return validDisplayName(name) && validSlug(slug) }

// CreateListeningProfile is test-only: it creates the pair without a root
// session check. It is deliberately absent from db.ProfileStore; production
// code must use CreateListeningProfileAsRoot.
func (s *Sqlite) CreateListeningProfile(ctx context.Context, name, slug, icon, token string) (*models.ListeningProfile, error) {
	return s.createListeningProfile(ctx, uuid.Nil, name, slug, icon, token)
}

// CreateListeningProfileAsRoot verifies the live root session in the creation transaction.
func (s *Sqlite) CreateListeningProfileAsRoot(ctx context.Context, session uuid.UUID, name, slug, icon, token string) (*models.ListeningProfile, error) {
	if session == uuid.Nil {
		return nil, db.ErrConflict
	}
	return s.createListeningProfile(ctx, session, name, slug, icon, token)
}

func (s *Sqlite) createListeningProfile(ctx context.Context, session uuid.UUID, name, slug, icon, token string) (*models.ListeningProfile, error) {
	if !validProfileIdentity(name, slug) {
		return nil, db.ErrInvalidInput
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Keep root session validation in the same write transaction as the new account.
	if session != uuid.Nil {
		if _, err := lockRootAccount(ctx, tx, session); err != nil {
			return nil, err
		}
	}
	userID, err := insertPendingAccount(ctx, tx, slug)
	if err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO listening_profiles(user_id,slug,display_name,avatar_icon,created_at) VALUES (?,?,?,NULLIF(?,''),unixepoch())`, userID, slug, strings.TrimSpace(name), icon)
	if err != nil {
		return nil, profileConstraint(err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO api_keys(key,profile_id,label,created_at) VALUES (?,?,'Initial key',unixepoch())`, token, id)
	if err != nil {
		return nil, err
	}
	profile, err := scanProfile(tx.QueryRowContext(ctx, `SELECT `+profileColumns+` FROM listening_profiles WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return profile, nil
}

// SetProfileAvatar stores the photo, the icon and the palette colour together (ISSUE-202); a nil colour clears it.
func (s *Sqlite) SetProfileAvatar(ctx context.Context, id int32, image, icon, color *string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE listening_profiles SET avatar_image_id=?,avatar_icon=?,avatar_color=? WHERE id=?`, image, icon, color, id)
	return affectedProfileRow(result, err)
}

// SetProfileHomeHidden stores the Home sections hidden by the profile owner (ISSUE-359).
func (s *Sqlite) SetProfileHomeHidden(ctx context.Context, id int32, hidden string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE listening_profiles SET home_hidden=? WHERE id=?`, hidden, id)
	return affectedProfileRow(result, err)
}
func (s *Sqlite) ProfileListenCount(ctx context.Context, id int32) (int64, error) {
	var count int64
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM listens WHERE profile_id=?`, id).Scan(&count)
	return count, err
}

// DeleteListeningProfile is test-only: it removes the pair without a root
// session check. It is deliberately absent from db.ProfileStore; production
// code must use DeleteListeningProfileAsRoot.
// Profile cascades also remove all receipt history and integrations.
func (s *Sqlite) DeleteListeningProfile(ctx context.Context, id int32, name string, count int64) error {
	return s.deleteListeningProfile(ctx, uuid.Nil, id, "", name, count)
}

// DeleteListeningProfileAsRoot verifies the live root session and confirmed profile in the delete transaction.
func (s *Sqlite) DeleteListeningProfileAsRoot(ctx context.Context, session uuid.UUID, id int32, slug, name string, count int64) error {
	if session == uuid.Nil || slug == "" {
		return db.ErrConflict
	}
	return s.deleteListeningProfile(ctx, session, id, slug, name, count)
}

func (s *Sqlite) deleteListeningProfile(ctx context.Context, session uuid.UUID, id int32, slug, name string, count int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Acquire the write lock before observing administrator counts.
	if session != uuid.Nil {
		if _, err := lockRootAccount(ctx, tx, session); err != nil {
			return err
		}
	}
	var userID int64
	err = tx.QueryRowContext(ctx, `DELETE FROM listening_profiles WHERE id=? AND display_name=? AND (?='' OR slug=?) AND (SELECT COUNT(*) FROM listens WHERE profile_id=?)=? RETURNING user_id`, id, name, slug, slug, id, count).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return db.ErrNotFound
	}
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM users WHERE id=? AND (role<>'admin' OR status<>'active' OR (SELECT COUNT(*) FROM users WHERE role='admin' AND status='active')>1)`, userID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return db.ErrLastAdmin
	}
	return tx.Commit()
}

// profileConstraint maps SQLite uniqueness failures without hiding operational errors.
func profileConstraint(err error) error {
	var e *sqlite3.Error
	if errors.As(err, &e) && (e.Code() == 2067 || e.Code() == 1555) {
		return db.ErrIdentityTaken
	}
	return err
}
