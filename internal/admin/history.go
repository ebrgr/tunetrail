package admin

import (
	"context"
	"io"

	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/importer"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/models"
)

// ExportHistory authorizes before the serializer can write even the first byte.
func ExportHistory(ctx context.Context, store interface {
	db.ProfileStore
	db.ExportStore
}, user *models.User, id int32, out io.Writer, versions ...string) error {
	version := export.ArchiveVersion
	if len(versions) != 0 {
		version = versions[0]
	}
	profile, err := AuthorizeProfile(ctx, store, user, id)
	if err != nil {
		return err
	}
	return export.ExportVersion(ctx, profile, store, out, version)
}

// ExportPackage is ExportHistory for the zip that also carries the covers (ISSUE-103), read from cache (#158).
func ExportPackage(ctx context.Context, store interface {
	db.ProfileStore
	db.ExportStore
}, cache *imagecache.Cache, user *models.User, id int32, out io.Writer) error {
	profile, err := AuthorizeProfile(ctx, store, user, id)
	if err != nil {
		return err
	}
	return export.ExportPackage(ctx, profile, store, cache, out)
}

// ImportHistory authorizes a server-selected destination before staging or parsing.
// Creating new musical identities with artwork/aliases is permitted by the user;
// it does not grant access to the shared catalog's editorial operations.
// The store must read sessions, because the actor's role decides the import provenance (#106).
// files carries the import settings of the server (#158).
func ImportHistory(ctx context.Context, store interface {
	SessionReader
	db.ProfileStore
	importer.UploadStore
}, files *importer.Importer, user *models.User, mb mbz.MusicBrainzCaller, id int32, format, filename string) (importer.Result, error) {
	if _, err := AuthorizeProfile(ctx, store, user, id); err != nil {
		return importer.Result{}, err
	}
	// Re-read the actor rather than trusting the caller's cached role for import provenance.
	identity, err := Authenticate(ctx, store, user.SessionID)
	if err != nil {
		return importer.Result{}, err
	}
	if identity.User.Role != models.UserRoleAdmin {
		ctx = importer.WithUntrustedImport(ctx)
	}
	return files.Upload(ctx, store, mb, id, format, filename)
}

// PreviewPersonalDelete limits the review to the authorized profile.
func PreviewPersonalDelete(ctx context.Context, store interface {
	db.ProfileStore
	db.ProfileDeleteStore
}, user *models.User, id int32, kind string, item int32) (db.ProfileDeletePlan, error) {
	if _, err := AuthorizeProfile(ctx, store, user, id); err != nil {
		return db.ProfileDeletePlan{}, err
	}
	return store.PreviewProfileDelete(ctx, id, kind, item)
}

// ApplyPersonalDelete reauthorizes the reviewed destination before transactional revalidation.
func ApplyPersonalDelete(ctx context.Context, store interface {
	db.ProfileStore
	db.ProfileDeleteStore
}, user *models.User, plan db.ProfileDeletePlan) (int64, error) {
	if _, err := AuthorizeProfile(ctx, store, user, plan.ProfileID); err != nil {
		return 0, err
	}
	return store.ApplyProfileDelete(ctx, plan)
}
