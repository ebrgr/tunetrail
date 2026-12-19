package handlers

import (
	"net/http"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// searchUsersLimit mirrors the upstream api.py SEARCH_USER_LIMIT.
const searchUsersLimit = 10

// LbzSearchUsersHandler serves the public user directory: every profile whose
// slug matches the search term is listed by user_name, public and private
// alike. The directory reveals no data beyond the slug; protected histories
// still demand the profile's own token through the statistics middleware.
func LbzSearchUsersHandler(store db.ProfileStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		users := []map[string]string{}
		if term := r.URL.Query().Get("search_term"); term != "" {
			profiles, err := store.SearchListeningProfiles(r.Context(), term, searchUsersLimit)
			if err != nil {
				listenbrainz.WriteError(w, "Cannot search users right now.", 503)
				return
			}
			for _, p := range profiles {
				users = append(users, map[string]string{"user_name": p.Slug})
			}
		}
		utils.WriteJSON(w, 200, map[string]any{"users": users})
	}
}
