package handlers

import (
	"net/http"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/imagecache"
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// exportResponse tracks whether the streaming response already started.
type exportResponse struct {
	http.ResponseWriter
	started bool
}

func (w *exportResponse) Write(data []byte) (int, error) {
	w.started = true
	return w.ResponseWriter.Write(data)
}

// ExportHandler requires a human capability even for public profiles.
// The package with covers reads them from cache (#158).
func ExportHandler(store interface {
	db.ExportStore
	db.ProfileStore
}, cache *imagecache.Cache) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// images=1 asks for the package with covers; the default stays the JSON history (ISSUE-103).
		images := r.URL.Query().Get("images") == "1"
		w.Header().Set("Content-Type", "application/json")
		ctx := r.Context()
		l := logger.FromContext(ctx)
		l.Debug().Msg("ExportHandler: Received request for export file")
		u := middleware.ProfileFromContext(ctx)
		if u == nil {
			l.Debug().Msg("ExportHandler: Unauthorized access")
			utils.WriteError(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if err := admin.AuthorizeAction(middleware.GetUserFromContext(ctx), admin.ManageProfile, u); err != nil {
			utils.WriteError(w, adminweb.PublicError(err), adminweb.ErrorStatus(err))
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		version := r.URL.Query().Get("version")
		if version == "" {
			version = export.ArchiveVersion
		}
		// Versions 1 and 2 stay available for earlier readers (ISSUE-103).
		if !export.IsSupported(version) || images && version != export.ArchiveVersion {
			utils.WriteError(w, "unsupported export version", http.StatusBadRequest)
			return
		}
		name := "tunetrail_export.json"
		if images {
			name = "tunetrail_images.zip"
			w.Header().Set("Content-Type", "application/zip")
		}
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		stream := &exportResponse{ResponseWriter: w}
		var err error
		if images {
			err = admin.ExportPackage(ctx, store, cache, middleware.GetUserFromContext(ctx), u.ID, stream)
		} else {
			err = admin.ExportHistory(ctx, store, middleware.GetUserFromContext(ctx), u.ID, stream, version)
		}
		if err != nil {
			l.Err(err).Msg("ExportHandler: Failed to create export file")
			if !stream.started {
				w.Header().Del("Content-Disposition")
				w.Header().Set("Content-Type", "application/json")
				utils.WriteError(w, "failed to create export file", http.StatusInternalServerError)
			}
			return
		}
	}
}
