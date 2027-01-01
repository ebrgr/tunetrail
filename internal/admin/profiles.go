package admin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/memkv"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/reconciliation"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"
)

var profilePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
var reservedProfiles = map[string]bool{"admin": true, "account": true, "login": true, "apis": true, "image": true, "public": true, "assets": true, "web-assets": true, "preview-assets": true, "artist": true, "album": true, "track": true, "chart": true, "listens": true, "rewind": true, "theme-helper": true}

// contextMutex preserves the shared profile lock while allowing image requests to cancel.
type contextMutex chan struct{}

// Lock serializes existing profile operations.
func (m contextMutex) Lock() { m <- struct{}{} }

// Unlock releases the profile operation.
func (m contextMutex) Unlock() { <-m }

// LockContext lets an image request stop waiting for the profile lock.
func (m contextMutex) LockContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case m <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-m
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

var profileMu = make(contextMutex, 1)

// ValidUsername is the single rule of a username and profile address (ISSUE-269).
func ValidUsername(name string) bool {
	return len(name) <= 64 && profilePattern.MatchString(name) && !reservedProfiles[name]
}

// ReservedUsername reports a well-formed identifier that the router keeps for itself.
func ReservedUsername(name string) bool { return reservedProfiles[name] }

// SuggestUsername converts free text to an identifier, or returns "" when none can be derived (ISSUE-269).
func SuggestUsername(text string) string {
	var out strings.Builder
	dash := false
	for _, r := range norm.NFD.String(strings.ToLower(text)) {
		switch {
		case unicode.Is(unicode.Mn, r):
			// An accent is dropped and its letter kept.
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			if dash && out.Len() > 0 {
				out.WriteByte('-')
			}
			dash = false
			out.WriteRune(r)
		default:
			dash = true
		}
		if out.Len() >= 64 {
			break
		}
	}
	name := out.String()
	name = strings.Trim(name[:min(len(name), 64)], "-")
	if !ValidUsername(name) {
		return ""
	}
	return name
}

// ValidateProfile rejects names and slugs that cannot be represented by the public router.
func ValidateProfile(name, slug, icon string) error {
	if strings.TrimSpace(name) == "" || len(name) > 200 || !utf8.ValidString(name) || !ValidUsername(slug) {
		return db.ErrInvalidInput
	}
	switch icon {
	case "", "music", "headphones", "disc", "radio", "user":
		return nil
	default:
		return db.ErrInvalidInput
	}
}

// Profile resolves stable identity and detects a stale slug after a rename.
func Profile(ctx context.Context, store db.ProfileStore, user *models.User, id int32, slug string) (*models.ListeningProfile, error) {
	if user == nil {
		return nil, ErrUnauthorized
	}
	if id <= 0 || slug == "" {
		return nil, db.ErrInvalidInput
	}
	p, err := AuthorizeProfile(ctx, store, user, id)
	if err != nil {
		return nil, err
	}
	if p.Slug != slug {
		return nil, db.ErrConflict
	}
	return p, nil
}

// CreateProfile preserves the store's atomic profile and initial-key transaction.
func CreateProfile(ctx context.Context, store db.ProfileStore, user *models.User, name, slug, icon string) (*models.ListeningProfile, error) {
	if err := AuthorizeService(ctx, store, user, ManageAccounts, nil); err != nil {
		return nil, err
	}
	if err := ValidateProfile(name, slug, icon); err != nil {
		return nil, err
	}
	token, err := utils.GenerateRandomString(48)
	if err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}
	// The service policy and the write transaction both verify current authority.
	return store.CreateListeningProfileAsRoot(ctx, user.SessionID, strings.TrimSpace(name), slug, icon, token)
}

// UpdateProfile keeps the same numeric identity and requires the caller's current slug.
// A slug also becomes the owner's username; nil leaves both as they are (ISSUE-269).
func UpdateProfile(ctx context.Context, store db.ProfileStore, user *models.User, id int32, expected, name string, slug *string, requireLogin *bool) (*models.ListeningProfile, error) {
	profileMu.Lock()
	defer profileMu.Unlock()
	if _, err := Profile(ctx, store, user, id, expected); err != nil {
		return nil, err
	}
	identifier := expected
	if slug != nil {
		identifier = *slug
	}
	if err := ValidateProfile(name, identifier, ""); err != nil {
		return nil, err
	}
	if err := store.UpdateListeningProfile(ctx, id, strings.TrimSpace(name), slug, requireLogin); err != nil {
		return nil, err
	}
	// A visibility change reaches open live streams at once (ISSUE-084).
	listening.Notify(id)
	return store.GetListeningProfileByID(ctx, id)
}

// SetHomeSections keeps the given sections on the Home of the profile and hides all the others, for
// every viewer. Only the owner decides it: the administrator role grants nothing here (ISSUE-359).
func SetHomeSections(ctx context.Context, store db.ProfileStore, user *models.User, id int32, expected string, shown []string) error {
	profileMu.Lock()
	defer profileMu.Unlock()
	profile, err := Profile(ctx, store, user, id, expected)
	if err != nil {
		return err
	}
	if profile.UserID != user.ID {
		return ErrForbidden
	}
	for _, key := range shown {
		if !slices.Contains(models.HomeSections, key) {
			return db.ErrInvalidInput
		}
	}
	var hidden []string
	for _, key := range models.HomeSections {
		if !slices.Contains(shown, key) {
			hidden = append(hidden, key)
		}
	}
	return store.SetProfileHomeHidden(ctx, id, strings.Join(hidden, ","))
}

// CreateKey generates an ingestion key for exactly one already resolved profile.
func CreateKey(ctx context.Context, store interface {
	db.ProfileStore
	db.UserStore
}, user *models.User, id int32, slug, label string) (*models.ApiKey, error) {
	profileMu.Lock()
	defer profileMu.Unlock()
	if _, err := Profile(ctx, store, user, id, slug); err != nil {
		return nil, err
	}
	label = strings.TrimSpace(label)
	if label == "" || len(label) > 100 || !utf8.ValidString(label) {
		return nil, db.ErrInvalidInput
	}
	key, err := utils.GenerateRandomString(48)
	if err != nil {
		return nil, err
	}
	return store.SaveApiKey(ctx, db.SaveApiKeyOpts{ProfileID: id, Key: key, Label: label})
}

// RenameKey enforces key/profile ownership in the store's WHERE clause.
func RenameKey(ctx context.Context, store db.ProfileStore, user *models.User, id int32, slug string, key int32, label string) error {
	profileMu.Lock()
	defer profileMu.Unlock()
	if _, err := Profile(ctx, store, user, id, slug); err != nil {
		return err
	}
	label = strings.TrimSpace(label)
	if key <= 0 || label == "" || len(label) > 100 || !utf8.ValidString(label) {
		return db.ErrInvalidInput
	}
	return store.UpdateProfileApiKeyLabel(ctx, key, id, label)
}

// RevokeKey cannot remove a key belonging to another profile.
func RevokeKey(ctx context.Context, store db.ProfileStore, user *models.User, id int32, slug string, key int32) error {
	profileMu.Lock()
	defer profileMu.Unlock()
	if _, err := Profile(ctx, store, user, id, slug); err != nil {
		return err
	}
	if key <= 0 {
		return db.ErrInvalidInput
	}
	if err := store.DeleteProfileApiKey(ctx, key, id); err != nil {
		return err
	}
	// Open streams that used this key re-check access and close (ISSUE-392).
	listening.Notify(id)
	return nil
}

// AvatarStore supplies both profile writes and global reference checks.
type AvatarStore interface {
	SessionReader
	db.ProfileStore
	db.ImageStore
}

// SetAvatar serializes profile avatar updates and never deletes a previously published image during a concurrent catalog write.
// A nil color keeps the current background, an empty one returns to the theme colour and any other value must be
// an exact palette entry (ISSUE-202). The image is saved in cache (#158).
func SetAvatar(ctx context.Context, store AvatarStore, cache *imagecache.Cache, user *models.User, id int32, slug, icon string, image io.ReadSeeker, color *string) (*models.ListeningProfile, error) {
	// Authorize before occupying a limited administrative image slot.
	if _, err := AuthorizeProfile(ctx, store, user, id); err != nil {
		return nil, err
	}
	ctx, release, err := AcquireImageAdmission(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := profileMu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer profileMu.Unlock()
	if _, err := AuthorizeProfile(ctx, store, user, id); err != nil {
		return nil, err
	}
	if err := ValidateProfile("avatar", slug, icon); err != nil {
		return nil, err
	}
	current, err := Profile(ctx, store, user, id, slug)
	if err != nil {
		return nil, err
	}
	// Validate the colour before any image is written, so a refused value leaves no orphan file behind.
	var colorValue *string
	switch {
	case color == nil:
		colorValue = current.AvatarColor
	case *color == "":
	case models.ValidAvatarColor(*color):
		v := *color
		colorValue = &v
	default:
		return nil, db.ErrInvalidInput
	}
	unlockPublication, err := cache.LockPublicationContext(ctx)
	if err != nil {
		return nil, err
	}
	defer unlockPublication()
	var imageID *string
	var iconValue *string
	if icon != "" {
		iconValue = &icon
	}
	if image != nil {
		// Rewind direct callers before the shared pipeline validates the content.
		if _, err := image.Seek(0, io.SeekStart); err != nil {
			return nil, fmt.Errorf("seek avatar: %w", err)
		}
		uid := uuid.New()
		if err := cache.SaveImageContext(ctx, uid, image); err != nil {
			return nil, fmt.Errorf("save avatar image: %w", err)
		}
		v := uid.String()
		imageID = &v
	}
	if err := store.SetProfileAvatar(ctx, id, imageID, iconValue, colorValue); err != nil {
		if imageID != nil {
			uid := uuid.MustParse(*imageID)
			used, checkErr := store.ImageHasAssociation(context.WithoutCancel(ctx), uid)
			if checkErr == nil && !used {
				_ = cache.DeleteImage(uid)
			}
		}
		return nil, fmt.Errorf("save avatar: %w", err)
	}
	// Prior image files are left for the existing global orphan collector, avoiding a reference-check/delete race.
	return store.GetListeningProfileByID(ctx, id)
}

// Keys returns credentials only for the explicitly resolved profile and administrator.
func Keys(ctx context.Context, store db.ProfileStore, user *models.User, id int32, slug string) ([]models.ApiKey, error) {
	if _, err := Profile(ctx, store, user, id, slug); err != nil {
		return nil, err
	}
	return store.GetApiKeysByProfileID(ctx, id)
}

// DeleteProfile confirms name/count atomically and preserves the shared catalog.
// An avatar that nothing else uses is removed from cache (#158). configDir is the configuration folder of the same installation, where
// the remembered reconciliation choices of the profile live (#162).
func DeleteProfile(ctx context.Context, store interface {
	db.ProfileStore
	db.ImageStore
}, cache *imagecache.Cache, configDir string, user *models.User, id int32, slug, name string, count int64) error {
	// Account/profile deletion is always a root capability.
	if err := AuthorizeService(ctx, store, user, ManageAccounts, nil); err != nil {
		return err
	}
	profileMu.Lock()
	defer profileMu.Unlock()
	p, err := Profile(ctx, store, user, id, slug)
	if err != nil {
		return err
	}
	if name == "" || count < 0 {
		return db.ErrInvalidInput
	}
	// Check the confirmed identity and session under the same write lock as the deletion.
	// Private reconciliation choices are removed under the same cross-process lock as imports.
	err = reconciliation.RemoveProfile(ctx, configDir, id, func() error {
		return store.DeleteListeningProfileAsRoot(ctx, user.SessionID, id, slug, name, count)
	})
	if errors.Is(err, db.ErrNotFound) {
		_, check := store.GetListeningProfileByID(ctx, id)
		if check == nil {
			return db.ErrConflict
		}
		return check
	}
	if err != nil {
		return err
	}
	memkv.Store.Delete(fmt.Sprintf("now-playing:%d", id))
	// Open streams re-check the profile and close (ISSUE-084).
	listening.Notify(id)
	if p.AvatarImageID != nil {
		uid, e := uuid.Parse(*p.AvatarImageID)
		if e == nil {
			unlock := cache.LockPublication()
			used, check := store.ImageHasAssociation(context.WithoutCancel(ctx), uid)
			if check == nil && !used {
				_ = cache.DeleteImage(uid)
			}
			unlock()
		}
	}
	return nil
}
