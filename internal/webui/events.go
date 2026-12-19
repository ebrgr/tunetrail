package webui

import (
	"bytes"
	"html/template"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// serveEvents streams "now playing changed" signals for one already authorized
// profile (ISSUE-084). Events carry only a state token; the page then asks for
// its own fragment through the normal read policy.
func (h *Pages) serveEvents(w http.ResponseWriter, r *http.Request, profile int32) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Add("Vary", "Cookie")
	// Another site must not be able to hold stream slots open.
	if r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	// GetHead routes HEAD here; it must never enter the loop.
	if r.Method == http.MethodHead {
		return
	}
	// ISSUE-392: the frame writer is shared with the network display stream.
	send := utils.EventSender(w)
	client, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		client = r.RemoteAddr
	}
	// Subscribe before the first read so no change can fall in between.
	signal, release, ok := listening.Subscribe(profile, client)
	if !ok {
		// EventSource gives up on a non-200 answer, so a full server asks it to wait.
		send("retry: 60000\n\n")
		return
	}
	defer release()
	// Sessions and visibility can change while the stream is open. The profile is
	// looked up by ID because a slug can move to another profile.
	allowed := func() bool {
		var user *models.User
		if h.options.Sessions != nil {
			if identity, err := adminweb.SessionIdentity(r, h.options.Sessions); err == nil {
				user = identity.User
			}
		}
		current, err := h.store.GetListeningProfileByID(r.Context(), profile)
		return err == nil && admin.AuthorizeAction(user, admin.ReadListening, current) == nil
	}
	interval, lifetime := h.options.Heartbeat, h.options.StreamLifetime
	if interval <= 0 {
		interval = 25 * time.Second
	}
	if lifetime <= 0 {
		lifetime = 5 * time.Minute
	}
	heartbeat := time.NewTicker(interval)
	defer heartbeat.Stop()
	end := time.NewTimer(lifetime)
	defer end.Stop()
	if !send("retry: 5000\n\n") {
		return
	}
	sent := ""
	for {
		token, expiresAt := listening.State(profile)
		if token != sent {
			if !allowed() || !send("event: now-playing\ndata: "+token+"\n\n") {
				return
			}
			sent = token
		}
		// Nothing else announces the end of a track, so wait for its expiry.
		var expiry <-chan time.Time
		if !expiresAt.IsZero() {
			expiry = time.After(time.Until(expiresAt))
		}
		select {
		case <-r.Context().Done():
			return
		case <-h.options.StreamsDone:
			return
		case <-end.C:
			return
		case <-signal:
			// A signal can also mean the profile turned private or was removed.
			if !allowed() {
				return
			}
		case <-expiry:
		case <-heartbeat.C:
			if !allowed() || !send(": ping\n\n") {
				return
			}
		}
	}
}

// servePlayingFragment renders only the "now playing" element of the home or of
// a media page, sharing Home metadata and favorite state after each live replacement.
func (h *Pages) servePlayingFragment(w http.ResponseWriter, r *http.Request, p LivePage, profile *models.ListeningProfile, parts []string) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Add("Vary", "Cookie")
	w.Header().Add("Vary", "X-TuneTrail-Partial")
	name, kind, id := "partial/now-playing-card", "", int64(0)
	if len(parts) == 3 && isMediaKind(parts[1]) {
		var err error
		name, kind = "partial/now-playing-row", parts[1]
		if id, err = strconv.ParseInt(parts[2], 10, 32); err != nil {
			http.NotFound(w, r)
			return
		}
	} else if len(parts) != 1 || strings.TrimSpace(parts[0]) == "" {
		http.NotFound(w, r)
		return
	}
	// Pair the token with the snapshot so concurrent submissions cannot label older metadata as current.
	playing, err := listening.ReadNowPlaying(r.Context(), h.store)
	p.PlayingToken = playing.Token
	var b bytes.Buffer
	if err == nil {
		if playing.CurrentlyPlaying && (kind == "" || mediaMatchesPlaying(kind, int32(id), playing.Track)) {
			item := playingItem(profile.Slug, playing)
			// ISSUE-366: the live fragment carries the same cover colour as the full page.
			item.Accent = playingAccent(r.Context(), item.Image.Small)
			p.Playing = &item
			// A live fragment must use the same favorite markers as the full document.
			if markerErr := h.markFavorites(r.Context(), &p); markerErr != nil {
				logger.FromContext(r.Context()).Err(markerErr).Msg("Favorite markers unavailable")
			}
		}
		var tmpl *template.Template
		if tmpl, err = localizedTemplates(h.templates, p.Locale); err == nil {
			err = tmpl.ExecuteTemplate(&b, name, p)
		}
	}
	if err != nil {
		logger.FromContext(r.Context()).Err(err).Msg("HTML now-playing fragment failed")
		http.Error(w, "Unable to read now playing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = b.WriteTo(w)
}
