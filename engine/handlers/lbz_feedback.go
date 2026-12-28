package handlers

import (
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/db"
	feedbackview "github.com/ebrgr/tunetrail/internal/feedback"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/google/uuid"
)

// feedbackUUID accepts canonical UUID text and normalizes case at the API boundary.
func feedbackUUID(raw string) (string, bool) {
	if raw == "" {
		return "", true
	}
	id, err := uuid.Parse(raw)
	return strings.ToLower(raw), err == nil && len(raw) == 36 && id != uuid.Nil
}

// LbzFeedbackWriteHandler binds writes exclusively to the authenticated profile.
// A lone MSID is resolved to the MBID of the newest mapped recording it names (#67).
func LbzFeedbackWriteHandler(store db.RecordingFeedbackReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MBID  string `json:"recording_mbid"`
			MSID  string `json:"recording_msid"`
			Score *int   `json:"score"`
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		// Upstream recording_feedback rejects every other top-level key (feedback_api.py).
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&body)
		var extra any
		if err != nil || decoder.Decode(&extra) != io.EOF || body.Score == nil || *body.Score < -1 || *body.Score > 1 {
			listenbrainz.WriteError(w, "Invalid JSON document submitted", 400)
			return
		}
		mbid, ok := feedbackUUID(body.MBID)
		msid, valid := feedbackUUID(body.MSID)
		if !ok || !valid || mbid == "" && msid == "" {
			listenbrainz.WriteError(w, "A valid recording_mbid or recording_msid is required", 400)
			return
		}
		if mbid == "" {
			catalog, err := store.FeedbackRecordingTracks(r.Context(), nil, []string{msid}, false, listenbrainz.DeriveRecordingMSID)
			if err != nil {
				listenbrainz.WriteError(w, "Cannot resolve recording feedback right now.", 503)
				return
			}
			for _, track := range catalog {
				if track.RecordingMSID == msid && track.RecordingMBID != "" {
					mbid = track.RecordingMBID
					break
				}
			}
		}
		if mbid != "" {
			msid = ""
		}
		if err := store.SetRecordingFeedback(r.Context(), db.RecordingFeedback{RecordingMBID: mbid, RecordingMSID: msid, Score: *body.Score, Created: time.Now().Unix()}, false); err != nil {
			listenbrainz.WriteError(w, "Cannot save recording feedback right now.", 503)
			return
		}
		utils.WriteJSON(w, 200, map[string]string{"status": "ok"})
	}
}

// LbzFeedbackHandler shares the statistics route's read policy and profile isolation.
func LbzFeedbackHandler(store db.RecordingFeedbackReader, forRecordings bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()

		// Reuse the ListenBrainz pagination parser, including arbitrarily large Python integers.
		count, err := lbzInteger(r, "count", 25, 1000)
		if err != nil {
			listenbrainz.WriteError(w, err.Error(), 400)
			return
		}
		offset, err := lbzInteger(r, "offset", 0, 1<<63-1)
		if err != nil {
			listenbrainz.WriteError(w, err.Error(), 400)
			return
		}
		var reportedOffset any = offset
		if raw := q.Get("offset"); raw != "" {
			n, _ := new(big.Int).SetString(strings.TrimSpace(raw), 10)
			reportedOffset = json.Number(n.String())
		}
		score := 0
		if values, ok := q["score"]; ok {
			score, err = strconv.Atoi(strings.TrimSpace(values[0]))
			if err != nil || score < -1 || score > 1 {
				listenbrainz.WriteError(w, "Score can have a value of 1 or -1.", 400)
				return
			}
		}

		metadata := false
		if raw := q.Get("metadata"); raw != "" {
			var err error
			metadata, err = strconv.ParseBool(raw)
			if err != nil {
				listenbrainz.WriteError(w, "Invalid metadata argument", 400)
				return
			}
		}
		feedback, err := store.RecordingFeedback(r.Context())
		if err != nil {
			listenbrainz.WriteError(w, "Cannot fetch recording feedback right now.", 503)
			return
		}
		var catalog []db.FeedbackTrack
		user := middleware.ProfileFromContext(r.Context()).Slug
		serialize := func(f db.RecordingFeedback) map[string]any {
			var mbid, msid, created any
			if f.Score != 0 {
				created = f.Created
			}
			if f.RecordingMBID != "" {
				mbid = f.RecordingMBID
			}
			if f.RecordingMSID != "" {
				msid = f.RecordingMSID
			}
			result := map[string]any{"recording_mbid": mbid, "recording_msid": msid, "score": f.Score, "created": created, "user_id": user}
			if metadata {
				for _, t := range catalog {
					if feedbackview.Matches(f, t) {
						result["track_metadata"] = t.Metadata
						break
					}
				}
			}
			return result
		}
		items := []map[string]any{}
		if forRecordings {
			var request struct {
				MBIDs []string `json:"recording_mbids"`
				MSIDs []string `json:"recording_msids"`
			}
			if r.Method == "POST" {
				d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128*1024))
				var extra any
				if d.Decode(&request) != nil || d.Decode(&extra) != io.EOF {
					listenbrainz.WriteError(w, "Invalid JSON document submitted", 400)
					return
				}
			} else {
				if q.Get("recording_mbids") != "" {
					request.MBIDs = strings.Split(q.Get("recording_mbids"), ",")
				}
				if q.Get("recording_msids") != "" {
					request.MSIDs = strings.Split(q.Get("recording_msids"), ",")
				}
			}
			if len(request.MBIDs)+len(request.MSIDs) == 0 || len(request.MBIDs)+len(request.MSIDs) > 1000 {
				listenbrainz.WriteError(w, "Provide between 1 and 1000 recording identifiers", 400)
				return
			}
			// Validate and normalize the entire request before reading any history.
			for _, ids := range [][]string{request.MBIDs, request.MSIDs} {
				for i, raw := range ids {
					id, ok := feedbackUUID(raw)
					if !ok || id == "" {
						listenbrainz.WriteError(w, "Invalid recording identifier", 400)
						return
					}
					ids[i] = id
				}
			}
			// Direct preferences already answer MBID requests and stored MSIDs.
			// History can also supply metadata or resolve an MSID to a saved MBID.
			hasSavedMBID := slices.ContainsFunc(feedback, func(f db.RecordingFeedback) bool { return f.RecordingMBID != "" })
			if metadata || len(request.MSIDs) > 0 && hasSavedMBID {
				catalog, err = store.FeedbackRecordingTracks(r.Context(), request.MBIDs, request.MSIDs, metadata, listenbrainz.DeriveRecordingMSID)
				if err != nil {
					listenbrainz.WriteError(w, "Cannot fetch feedback metadata right now.", 503)
					return
				}
			}
			for kind, ids := range [][]string{request.MBIDs, request.MSIDs} {
				for _, id := range ids {
					f := db.RecordingFeedback{}
					if kind == 0 {
						f.RecordingMBID = id
					} else {
						f.RecordingMSID = id
					}
					resolved := ""
					if kind == 1 {
						for _, t := range catalog {
							if t.RecordingMSID == id && t.RecordingMBID != "" {
								resolved = t.RecordingMBID
								break
							}
						}
					}
					for _, saved := range feedback {
						if kind == 0 && saved.RecordingMBID == id || kind == 1 && (saved.RecordingMSID == id || resolved != "" && saved.RecordingMBID == resolved) {
							f.Score = saved.Score
							f.Created = saved.Created
							break
						}
					}
					items = append(items, serialize(f))
				}
			}
			utils.WriteJSON(w, 200, map[string]any{"feedback": items})
			return
		}
		filtered := []db.RecordingFeedback{}
		for _, f := range feedback {
			if score == 0 || score == f.Score {
				filtered = append(filtered, f)
			}
		}
		start := int(min(int64(len(filtered)), offset))
		end := min(len(filtered), start+int(count))
		// Only the entries of this page are matched with the history (#67).
		if metadata {
			catalog, err = feedbackview.EntryTracks(r.Context(), store, filtered[start:end])
			if err != nil {
				listenbrainz.WriteError(w, "Cannot fetch feedback metadata right now.", 503)
				return
			}
		}
		for i := start; i < end; i++ {
			items = append(items, serialize(filtered[i]))
		}
		utils.WriteJSON(w, 200, map[string]any{"feedback": items, "count": len(items), "total_count": len(filtered), "offset": reportedOffset})
	}
}
