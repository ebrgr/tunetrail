package handlers

import (
	"net/http"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// writeRelayDiagnostic gives only a broad class to callers who are not instance administrators.
func writeRelayDiagnostic(w http.ResponseWriter, r *http.Request, d *relay.ValidationError, status int) {
	ctx := r.Context()
	if p := middleware.ProfileFromContext(ctx); p != nil {
		relay.LogDiagnostic(ctx, p.ID, d.Diagnostic, time.Now())
	}
	body := map[string]string{"class": d.PublicClass()}
	if admin.AuthorizeAction(middleware.GetUserFromContext(ctx), admin.ManageServer, nil) == nil {
		body["reason"] = d.Diagnostic.Code
		body["instruction"] = relay.Remedy(d.Diagnostic.Code)
		body["scheme"] = d.Diagnostic.Scheme
		body["host_port"] = d.Diagnostic.HostPort()
		body["range_category"] = d.Diagnostic.Category
	}
	utils.WriteJSON(w, status, body)
}
