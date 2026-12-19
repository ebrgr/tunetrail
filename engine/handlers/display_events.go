package handlers

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/utils"
)

// Stream timings match the browser stream (ISSUE-084). The lifetime frees the
// slot of a display that vanished without closing its connection.
const (
	displayHeartbeat = 25 * time.Second
	displayLifetime  = 5 * time.Minute
)

type displayEventsStore interface {
	db.TrackStore
	db.ProfileStore
}

// DisplayEventsHandler pushes the display state of one profile as Server-Sent
// Events (ISSUE-392): a "track" event on connect and on every change, including
// expiry. It must run behind middleware.DisplayRead; done ends the stream on
// server shutdown.
func DisplayEventsHandler(store displayEventsStore, done <-chan struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		profile := middleware.ProfileFromContext(ctx).ID
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-Accel-Buffering", "no")
		// GetHead routes HEAD here; it must never enter the loop.
		if r.Method == http.MethodHead {
			return
		}
		client, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			client = r.RemoteAddr
		}
		// Subscribe before the first read so no change can fall in between.
		signal, release, ok := listening.SubscribeDevice(profile, client)
		if !ok {
			w.Header().Set("Retry-After", "60")
			utils.WriteError(w, "too many open streams", http.StatusServiceUnavailable)
			return
		}
		defer release()

		// Visibility and keys can change while the stream is open. The profile is
		// looked up by ID because a slug can move to another profile.
		allowed := func() (string, bool) {
			current, err := store.GetListeningProfileByID(ctx, profile)
			if err != nil {
				// A removed profile is expected; a store failure must not end silently.
				if !errors.Is(err, db.ErrNotFound) && ctx.Err() == nil {
					logger.FromContext(ctx).Err(err).Msg("Display stream profile lookup failed")
				}
				return "", false
			}
			ok, err := middleware.DisplayAllowed(r, store, current)
			if err != nil {
				logger.FromContext(ctx).Err(err).Msg("Display stream access check failed")
			}
			return current.Slug, ok && err == nil
		}

		send := utils.EventSender(w)
		if !send("retry: 5000\n\n") {
			return
		}
		heartbeat := time.NewTicker(displayHeartbeat)
		defer heartbeat.Stop()
		end := time.NewTimer(displayLifetime)
		defer end.Stop()
		sent := ""
		for {
			token, expiresAt := listening.State(profile)
			if token != sent {
				slug, ok := allowed()
				if !ok {
					return
				}
				now, err := listening.ReadNowPlaying(ctx, store)
				if err != nil {
					logger.FromContext(ctx).Err(err).Msg("Display now-playing read failed")
					return
				}
				data, err := json.Marshal(newDisplayState(now, slug))
				if err != nil || !send("event: track\ndata: "+string(data)+"\n\n") {
					return
				}
				sent = now.Token
			}
			// Nothing else announces the end of a track, so wait for its expiry.
			var expiry <-chan time.Time
			if !expiresAt.IsZero() {
				expiry = time.After(time.Until(expiresAt))
			}
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-end.C:
				return
			case <-signal:
				// A signal can also mean access was withdrawn.
				if _, ok := allowed(); !ok {
					return
				}
			case <-expiry:
			case <-heartbeat.C:
				if _, ok := allowed(); !ok || !send(": ping\n\n") {
					return
				}
			}
		}
	}
}
