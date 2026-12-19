package handlers

import (
	"net/http"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/utils"
)

func ListProfilesHandler(store db.ProfileStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		profiles, err := store.ListListeningProfiles(r.Context())
		if err != nil {
			utils.WriteError(w, "failed to list profiles", 500)
			return
		}
		utils.WriteJSON(w, 200, profiles)
	}
}
func GetProfileHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		utils.WriteJSON(w, 200, middleware.ProfileFromContext(r.Context()))
	}
}
