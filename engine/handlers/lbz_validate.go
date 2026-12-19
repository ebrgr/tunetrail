package handlers

import (
	"errors"
	"net/http"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/utils"
)

type LbzValidateResponse struct {
	Code     int    `json:"code"`
	Message  string `json:"message"`
	Valid    bool   `json:"valid"`
	UserName string `json:"user_name,omitempty"`
}

// LbzValidateTokenHandler follows ListenBrainz's 200/valid:false contract for any live player key.
// The legacy query fallback follows api.py at f332f815; request loggers omit all queries.
func LbzValidateTokenHandler(store db.ProfileStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		token := r.URL.Query().Get("token")
		header := r.Header.Get("Authorization")
		if strings.HasPrefix(strings.ToLower(header), "token ") {
			// Upstream splits on a literal space and uses the second component.
			token = strings.Split(header, " ")[1]
		}
		if token == "" {
			listenbrainz.WriteError(w, "You need to provide an Authorization token.", 400)
			return
		}
		p, err := store.GetProfileByAPIKey(r.Context(), token)
		if err != nil && !errors.Is(err, db.ErrNotFound) {
			listenbrainz.WriteError(w, "failed to validate API key", 500)
			return
		}
		response := LbzValidateResponse{Code: 200, Message: "Token invalid."}
		if err == nil {
			response.Valid = true
			response.Message = "Token valid."
			response.UserName = p.Slug
		}
		utils.WriteJSON(w, 200, response)
	}
}
