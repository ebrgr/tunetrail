package webui

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/db"
	feedbackview "github.com/ebrgr/tunetrail/internal/feedback"
)

// FavoriteAction authorizes a human session independently from scrobbler credentials.
func (h *Pages) FavoriteAction(w http.ResponseWriter, r *http.Request) {
	adminweb.SameOrigin(http.HandlerFunc(h.favoriteAction)).ServeHTTP(w, r)
}

// favoriteAction accepts only an explicit love/unlove operation for a heard occurrence.
func (h *Pages) favoriteAction(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(parts) != 3 {
		http.NotFound(w, r)
		return
	}
	profile, err := h.store.GetListeningProfile(r.Context(), parts[0])
	if err != nil {
		http.NotFound(w, r)
		return
	}
	actor, err := adminweb.SessionIdentity(r, h.options.Sessions)
	if err != nil || admin.AuthorizeAction(actor.User, admin.ManageProfile, profile) != nil {
		http.NotFound(w, r)
		return
	}
	store, ok := h.store.(db.FeedbackStore)
	if !ok {
		http.Error(w, "Unable to save favorite", 503)
		return
	}
	id, err := strconv.ParseInt(parts[2], 10, 32)
	if err != nil || id <= 0 {
		http.Error(w, "Invalid track", 400)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err = r.ParseForm(); err != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	score, err := strconv.Atoi(r.PostForm.Get("score"))
	if err != nil || (score != 0 && score != 1) {
		http.Error(w, "Invalid score", 400)
		return
	}
	ctx := db.WithProfile(r.Context(), profile.ID)
	// Only the posted occurrence is resolved, never the whole history.
	catalog, err := feedbackview.FeedbackTracks(ctx, store, []int32{int32(id)})
	if err != nil {
		http.Error(w, "Unable to resolve track", 503)
		return
	}
	for _, track := range catalog {
		if track.OccurrenceID == int32(id) {
			f := db.RecordingFeedback{RecordingMBID: track.RecordingMBID, Score: score, Created: h.options.Now().Unix()}
			if f.RecordingMBID == "" {
				f.RecordingMSID = track.RecordingMSID
			}
			// An explicit unlove also removes a still-matching MSID preference after MBID enrichment.
			if score == 0 {
				saved, readErr := store.RecordingFeedback(ctx)
				if readErr != nil {
					http.Error(w, "Unable to save favorite", 503)
					return
				}
				for _, old := range saved {
					if old.RecordingMSID != "" {
						for _, candidate := range catalog {
							if candidate.OccurrenceID == int32(id) && feedbackMatches(old, candidate) {
								old.Score = 0
								if err = store.SetRecordingFeedback(ctx, old, false); err != nil {
									http.Error(w, "Unable to save favorite", 503)
									return
								}
								break
							}
						}
					}
				}
			}
			if err = store.SetRecordingFeedback(ctx, f, false); err != nil {
				http.Error(w, "Unable to save favorite", 503)
				return
			}
			// Reuse the read-page allowlist and keep returns inside this profile.
			destination := adminweb.SafeReturn(r.PostForm.Get("return"))
			if !strings.HasPrefix(destination, "/"+profile.Slug+"/") && destination != "/"+profile.Slug && !strings.HasPrefix(destination, "/"+profile.Slug+"?") {
				destination = ""
			}
			if destination == "" {
				destination = mediaURL(profile.Slug, "track", int32(id))
			}
			http.Redirect(w, r, destination, http.StatusSeeOther)
			return
		}
	}
	http.NotFound(w, r)
}

// favoriteData resolves the whole profile catalog for the favorites page, which
// must find each preference among everything heard.
func (h *Pages) favoriteData(ctx context.Context) ([]db.RecordingFeedback, []db.FeedbackTrack, error) {
	store, ok := h.store.(db.FeedbackStore)
	if !ok {
		return nil, nil, nil
	}
	feedback, err := store.RecordingFeedback(ctx)
	if err != nil || !slices.ContainsFunc(feedback, loved) {
		return feedback, nil, err
	}
	catalog, err := feedbackview.FeedbackCatalog(ctx, store)
	return feedback, catalog, err
}

// loved tells a heart from a stored dislike.
func loved(f db.RecordingFeedback) bool { return f.Score == 1 }

// feedbackMatches compares portable keys without treating missing identities as equal.
func feedbackMatches(f db.RecordingFeedback, t db.FeedbackTrack) bool {
	return f.RecordingMBID != "" && f.RecordingMBID == t.RecordingMBID || f.RecordingMSID != "" && f.RecordingMSID == t.RecordingMSID
}

// markFavorites resolves favorite state for list markers and their mutation labels.
// Its cost follows the tracks on the page, not the history (ISSUE-360).
func (h *Pages) markFavorites(ctx context.Context, p *LivePage) error {
	store, ok := h.store.(db.FeedbackStore)
	if !ok {
		return nil
	}
	feedback, err := store.RecordingFeedback(ctx)
	if err != nil || !slices.ContainsFunc(feedback, loved) {
		return err
	}
	items := trackItems(p)
	ids := make([]int32, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}
	slices.Sort(ids)
	catalog, err := feedbackview.FeedbackTracks(ctx, store, slices.Compact(ids))
	if err != nil {
		return err
	}

	marked := map[int32]bool{}
	for _, t := range catalog {
		if slices.ContainsFunc(feedback, func(f db.RecordingFeedback) bool { return loved(f) && feedbackMatches(f, t) }) {
			marked[t.OccurrenceID] = true
		}
	}
	for _, item := range items {
		item.Favorite = marked[item.ID]
	}
	return nil
}

// trackItems lists every track of a document that can carry a heart.
func trackItems(p *LivePage) []*Item {
	var items []*Item
	add := func(item *Item) {
		if strings.Contains(item.URL, "/track/") {
			items = append(items, item)
		}
	}
	if p.Playing != nil {
		add(p.Playing)
	}
	for i := range p.Items {
		add(&p.Items[i])
	}
	for i := range p.Listens {
		add(&p.Listens[i].Item)
	}
	// The rediscovery list of the Home shows the same heart as every other list (ISSUE-301).
	if p.Rediscovery != nil {
		for i := range p.Rediscovery.Items {
			add(&p.Rediscovery.Items[i].Item)
		}
	}
	for i := range p.Sessions {
		for j := range p.Sessions[i].Listens {
			add(&p.Sessions[i].Listens[j].Item)
		}
	}
	for i := range p.Cards {
		for j := range p.Cards[i].Items {
			add(&p.Cards[i].Items[j])
		}
	}
	if p.Media != nil {
		add(&p.Media.Item)
		for i := range p.Media.TopTracks.Items {
			add(&p.Media.TopTracks.Items[i])
		}
	}
	return items
}

// serveFavorites keeps orphan preferences visible without borrowing another profile's metadata.
func (h *Pages) serveFavorites(w http.ResponseWriter, r *http.Request, p LivePage) {
	feedback, catalog, err := h.favoriteData(r.Context())
	if err != nil {
		h.fail(w, r, p, 500)
		return
	}
	page := 1
	if raw := r.URL.Query().Get("page"); raw != "" {
		page, err = strconv.Atoi(raw)
		if err != nil || page < 1 {
			h.fail(w, r, p, 400)
			return
		}
	}
	items := []Item{}
	for _, f := range feedback {
		if f.Score != 1 {
			continue
		}
		identity := f.RecordingMBID
		if identity == "" {
			identity = f.RecordingMSID
		}
		item := Item{Title: identity, Favorite: true, Unheard: true}
		if f.RecordingMBID != "" {
			item.URL = "https://musicbrainz.org/recording/" + f.RecordingMBID
		}
		for _, t := range catalog {
			if feedbackMatches(f, t) {
				item.Title, _ = t.Metadata["track_name"].(string)
				artist, _ := t.Metadata["artist_name"].(string)
				item.ID = t.OccurrenceID
				item.URL = mediaURL(p.Profile.Slug, "track", t.OccurrenceID)
				item.Artists = []Link{{Label: artist}}
				item.Unheard = false
				break
			}
		}
		items = append(items, item)
	}
	p.Section, p.Title = "favorites", "Favorites"
	// Clamp before multiplying so an extreme page cannot overflow a slice offset.
	page = min(page, len(items)/25+1)
	start := min(len(items), (page-1)*25)
	end := min(len(items), start+25)
	p.Items = items[start:end]
	p.Pager = Pager{Current: page, Count: int64(len(items))}
	if page > 1 {
		p.Pager.Previous = "?page=" + strconv.Itoa(page-1)
	}
	if end < len(items) {
		p.Pager.Next = "?page=" + strconv.Itoa(page+1)
	}
	h.render(w, r, p)
}
