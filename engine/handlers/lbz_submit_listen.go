package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/catalog"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/ebrgr/tunetrail/internal/relay"
	"github.com/ebrgr/tunetrail/internal/utils"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

type LbzListenType string

const (
	ListenTypeSingle     LbzListenType = "single"
	ListenTypePlayingNow LbzListenType = "playing_now"
	ListenTypeImport     LbzListenType = "import"
)

type LbzSubmitListenRequest struct {
	ListenType LbzListenType            `json:"listen_type,omitempty"`
	Payload    []LbzSubmitListenPayload `json:"payload,omitempty"`
	// rawTrackMeta keeps each payload's track_metadata object verbatim so the
	// now-playing endpoint can echo every submitted key, like upstream does.
	rawTrackMeta [][]byte
	trailingJSON bool
}

type LbzSubmitListenPayload = listenbrainz.LbzSubmitListenPayload
type LbzTrackMeta = listenbrainz.LbzTrackMeta
type LbzArtist = listenbrainz.LbzArtist
type LbzMBIDMapping = listenbrainz.LbzMBIDMapping
type LbzAdditionalInfo = listenbrainz.LbzAdditionalInfo

const (
	maxListensPerRequest = 1000
	maxListenBodyBytes   = 10240 * maxListensPerRequest
)

var errTooManyListens = errors.New("payload exceeds maximum listen count")

// decodeListenRequest caps the array before allocating another typed payload.
func decodeListenRequest(reader io.Reader) (LbzSubmitListenRequest, error) {
	var result LbzSubmitListenRequest
	dec := json.NewDecoder(reader)
	token, err := dec.Token()
	if err != nil {
		return result, err
	}
	if token == nil {
		return result, nil
	}
	if token != json.Delim('{') {
		return result, errors.New("expected request object")
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return result, err
		}
		name, ok := key.(string)
		if !ok {
			return result, errors.New("expected field name")
		}
		switch {
		case strings.EqualFold(name, "listen_type"):
			if err := dec.Decode(&result.ListenType); err != nil {
				return result, err
			}
		case strings.EqualFold(name, "payload"):
			t, err := dec.Token()
			if err != nil {
				return result, err
			}
			result.Payload = nil
			if t == nil {
				continue
			}
			if t != json.Delim('[') {
				return result, errors.New("expected payload array")
			}
			for dec.More() {
				if len(result.Payload) >= maxListensPerRequest {
					return result, errTooManyListens
				}
				var rawItem json.RawMessage
				if err := dec.Decode(&rawItem); err != nil {
					return result, err
				}
				var item LbzSubmitListenPayload
				if err := json.Unmarshal(rawItem, &item); err != nil {
					return result, err
				}
				var envelope struct {
					TrackMetadata json.RawMessage `json:"track_metadata"`
				}
				// The typed decode above already validated this object; a failure
				// here only skips the now-playing echo, never the submission.
				if err := json.Unmarshal(rawItem, &envelope); err != nil {
					envelope.TrackMetadata = nil
				}
				result.rawTrackMeta = append(result.rawTrackMeta, envelope.TrackMetadata)
				result.Payload = append(result.Payload, item)
			}
			if _, err := dec.Token(); err != nil {
				return result, err
			}
		default:
			var ignored json.RawMessage
			if err := dec.Decode(&ignored); err != nil {
				return result, err
			}
		}
	}
	_, err = dec.Token()
	if err == nil {
		// Report trailing data only to active admission, preserving legacy decoding.
		_, trailing := dec.Token()
		result.trailingJSON = !errors.Is(trailing, io.EOF)
	}
	return result, err
}

type submitListenHandlerStore interface {
	db.ArtistStore
	db.AlbumStore
	db.TrackStore
	AdmitOccurrence(context.Context, ingest.Batch) ([]ingest.Result, error)
}

// LbzSubmitListenHandler applies the upstream 10,240,000-byte bound before decoding or relaying.
// A playing-now notice is answered after local reads; playback resolves its track later (#102).
func LbzSubmitListenHandler(store submitListenHandlerStore, mbzc mbz.MusicBrainzCaller, playback *catalog.PlaybackResolver) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		receivedAt := time.Now()
		l := logger.FromContext(r.Context())

		l.Debug().Msg("LbzSubmitListenHandler: Received request to submit listens")

		r.Body = http.MaxBytesReader(w, r.Body, maxListenBodyBytes)
		requestBytes, err := io.ReadAll(r.Body)
		if err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				listenbrainz.WriteError(w, "Payload too large. Payload cannot exceed 10240000 bytes", http.StatusBadRequest)
				return
			}
			l.Err(err).Msg("LbzSubmitListenHandler: Failed to read request body")
			listenbrainz.WriteError(w, "failed to read request body", http.StatusBadRequest)
			return
		}

		normalized, err := listenbrainz.ValidateSubmit(requestBytes, receivedAt)
		if err != nil {
			listenbrainz.WriteError(w, err.Error(), 400)
			return
		}
		req, err := decodeListenRequest(bytes.NewReader(normalized))
		if errors.Is(err, errTooManyListens) {
			listenbrainz.WriteError(w, "Too many listens. You may not submit more than 1000 listens at once.", http.StatusBadRequest)
			return
		}
		if err != nil {
			l.Err(err).Msg("LbzSubmitListenHandler: Failed to decode request")
			listenbrainz.WriteError(w, "failed to decode request", http.StatusBadRequest)
			return
		}

		profile := middleware.ProfileFromContext(r.Context())
		if profile == nil {
			l.Debug().Msg("LbzSubmitListenHandler: Unauthorized request (user context is nil)")
			listenbrainz.WriteError(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		// Log only bounded counts; the payload may contain personal or sensitive metadata.
		l.Info().Int("listen_count", len(req.Payload)).Msg("LbzSubmitListenHandler: Parsed request")

		// A historical ACK follows durable occurrence admission.
		if req.ListenType != ListenTypePlayingNow {
			batch, invalid := listenIngestBatch(profile.ID, req, r.Header.Get("Idempotency-Key"), receivedAt)
			if invalid != nil {
				listenbrainz.WriteError(w, invalid.Error(), http.StatusBadRequest)
				return
			}
			batch.APIKeyID = profile.IngestionKeyID
			if _, err := store.AdmitOccurrence(r.Context(), batch); err != nil {
				if _, ok := errors.AsType[*ingest.ErrUnavailable](err); ok {
					l.Warn().Msg("ListenBrainz receipt storage unavailable")
					w.Header().Set("Retry-After", "1")
					listenbrainz.WriteError(w, "listen receipt storage unavailable", http.StatusServiceUnavailable)
					return
				}
				l.Warn().Msg("ListenBrainz receipt failed")
				listenbrainz.WriteError(w, "internal server error", http.StatusInternalServerError)
				return
			}
			writeListenOK(w)
			return
		}

		for i, payload := range req.Payload {
			if payload.TrackMeta.ArtistName == "" || payload.TrackMeta.TrackName == "" {
				l.Debug().Msg("LbzSubmitListenHandler: Artist name or track name are missing")
				listenbrainz.WriteError(w, "Artist name or track name are missing", http.StatusBadRequest)
				return
			}

			artistMbzIDs, err := utils.ParseUUIDSlice(payload.TrackMeta.AdditionalInfo.ArtistMBIDs)
			if err != nil {
				l.Debug().AnErr("error", err).Msg("LbzSubmitListenHandler: Failed to parse one or more UUIDs")
			}
			if len(artistMbzIDs) < 1 {
				l.Debug().AnErr("error", err).Msg("LbzSubmitListenHandler: Attempting to parse artist UUIDs from mbid_mapping")
				// ISSUE-170: keep the mapped IDs; the previous call discarded its result.
				artistMbzIDs, err = utils.ParseUUIDSlice(payload.TrackMeta.MBIDMapping.ArtistMBIDs)
				if err != nil {
					l.Debug().AnErr("error", err).Msg("LbzSubmitListenHandler: Failed to parse one or more UUIDs")
				}
			}
			rgMbzID, err := uuid.Parse(payload.TrackMeta.AdditionalInfo.ReleaseGroupMBID)
			if err != nil {
				rgMbzID = uuid.Nil
			}
			releaseMbzID, err := uuid.Parse(payload.TrackMeta.AdditionalInfo.ReleaseMBID)
			if err != nil {
				releaseMbzID, err = uuid.Parse(payload.TrackMeta.MBIDMapping.ReleaseMBID)
				if err != nil {
					releaseMbzID = uuid.Nil
				}
			}
			recordingMbzID, err := uuid.Parse(payload.TrackMeta.AdditionalInfo.RecordingMBID)
			if err != nil {
				recordingMbzID, err = uuid.Parse(payload.TrackMeta.MBIDMapping.RecordingMBID)
				if err != nil {
					recordingMbzID = uuid.Nil
				}
			}

			var client string
			if payload.TrackMeta.AdditionalInfo.MediaPlayer != "" {
				client = payload.TrackMeta.AdditionalInfo.MediaPlayer
			} else if payload.TrackMeta.AdditionalInfo.SubmissionClient != "" {
				client = payload.TrackMeta.AdditionalInfo.SubmissionClient
			}

			var duration int32
			if payload.TrackMeta.AdditionalInfo.Duration != 0 {
				duration = payload.TrackMeta.AdditionalInfo.Duration
			} else if payload.TrackMeta.AdditionalInfo.DurationMs != 0 {
				duration = payload.TrackMeta.AdditionalInfo.DurationMs / 1000
			}

			// A zero value distinguishes a timestamp-free repeat from an explicit start.
			var listenedAt time.Time
			if payload.OriginalListenedAt != "" || payload.ListenedAt != 0 {
				listenedAt = time.Unix(int64(payload.ListenedAt), 0)
				// Even Go's zero-time timestamp is an explicit, implausible start.
				if listenedAt.IsZero() {
					listenedAt = receivedAt
				}
			}

			var artistMbidMap []catalog.ArtistMbidMap
			for _, a := range payload.TrackMeta.MBIDMapping.Artists {
				if a.ArtistMBID == "" || a.ArtistName == "" {
					continue
				}
				mbid, err := uuid.Parse(a.ArtistMBID)
				if err != nil {
					l.Debug().AnErr("error", err).Msgf("LbzSubmitListenHandler: Failed to parse UUID for artist '%s'", a.ArtistName)
				}
				artistMbidMap = append(artistMbidMap, catalog.ArtistMbidMap{Artist: a.ArtistName, Mbid: mbid})
			}

			// The now-playing endpoint echoes the submitted track_metadata
			// verbatim; the raw capture above keeps every unknown key.
			var nowPlayingMeta listening.SubmittedMetadata
			if i < len(req.rawTrackMeta) {
				nowPlayingMeta.TrackMeta = req.rawTrackMeta[i]
			}
			opts := catalog.SubmitListenOpts{
				MbzCaller: mbzc,
				// A comma-joined credit splits only when Spotify artist IDs confirm the count (ISSUE-299).
				ArtistNames:        payload.TrackMeta.InferredArtistNames(),
				Artist:             payload.TrackMeta.ArtistName,
				ArtistMbzIDs:       artistMbzIDs,
				TrackTitle:         payload.TrackMeta.TrackName,
				RecordingMbzID:     recordingMbzID,
				ReleaseTitle:       payload.TrackMeta.ReleaseName,
				ReleaseMbzID:       releaseMbzID,
				ReleaseGroupMbzID:  rgMbzID,
				ArtistMbidMappings: artistMbidMap,
				Duration:           duration,
				Time:               listenedAt,
				ReceivedAt:         receivedAt,
				ProfileID:          profile.ID,
				Client:             client,
				NowPlayingMeta:     nowPlayingMeta,
			}

			// Each notification updates playback, even when other requests resolve the same track.
			err = playback.Publish(r.Context(), opts)
			if err != nil {
				l.Err(err).Msg("LbzSubmitListenHandler: Failed to submit listen")
				// Set the content type before committing the response status.
				listenbrainz.WriteError(w, "internal server error", http.StatusInternalServerError)
				return
			}
		}

		relayListenRequest(r.Context(), store, profile.ID, requestBytes, l)
		l.Debug().Msg("LbzSubmitListenHandler: Successfully processed listens")
		if r.URL.Query().Get("return_msid") != "" {
			utils.WriteJSON(w, 200, map[string]any{"status": "ok", "recording_msid": listenbrainz.RecordingMSID(req.Payload[0].TrackMeta.RecordingMSIDInput()).String()})
			return
		}
		writeListenOK(w)
	}
}

// writeListenOK preserves the ListenBrainz response body and status.
func writeListenOK(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("{\"status\": \"ok\"}")) //nolint:errcheck // the client is gone; nothing left to answer
}

// nowPlayingRelaySlots bounds best-effort work without delaying the player.
var nowPlayingRelaySlots = make(chan struct{}, 4)

// NowPlayingRelayStore selects the approved destination of a playing-now notice. It stays out of
// submitListenHandlerStore because the notice is best effort: without it nothing is forwarded.
// The production store must have it, and the engine checks that at build time (#106).
type NowPlayingRelayStore interface {
	NowPlayingRelayTarget(context.Context, int32) (string, string, relay.NetworkPolicy, error)
}

// relayListenRequest schedules a single policy-checked attempt when capacity is available.
func relayListenRequest(ctx context.Context, store submitListenHandlerStore, profile int32, body []byte, l *zerolog.Logger) {
	target, ok := store.(NowPlayingRelayStore)
	if !ok {
		return
	}
	select {
	case nowPlayingRelaySlots <- struct{}{}:
	default:
		return
	}
	go func() {
		defer func() { <-nowPlayingRelaySlots }()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		base, token, policy, err := target.NowPlayingRelayTarget(ctx, profile)
		if err != nil || base == "" || token == "" {
			return
		}
		result := relay.NewDeliverer(policy, nil).Deliver(ctx, base+"/submit-listens", token, body)
		if result.Class != relay.Success {
			l.Warn().Msg("ListenBrainz relay submission failed")
		}
	}()
}

// listenIngestBatch supplies the legacy prefix and the validation result for active admission.
func listenIngestBatch(profile int32, req LbzSubmitListenRequest, key string, receivedAt time.Time) (ingest.Batch, error) {
	operation := string(ListenTypeSingle)
	if req.ListenType == ListenTypeImport {
		operation = string(ListenTypeImport)
	}
	batch := ingest.Batch{ProfileID: profile, Source: ingest.ShadowSourceListenBrainz, Operation: operation, ReceivedAt: receivedAt}
	if key != "" {
		batch.ClientKey = ingest.Digest([]byte(key))
	}
	var invalid error
	if req.trailingJSON {
		invalid = errors.New("unexpected data after listen request")
	}
	for ordinal, payload := range req.Payload {
		meta := payload.TrackMeta
		if meta.ArtistName == "" || meta.TrackName == "" {
			return batch, errors.New("Artist name or track name are missing")
		}
		item := ingest.Item{Ordinal: ordinal, Snapshot: ingest.ListenBrainzSnapshot(meta)}
		// Zero seconds use the receipt time, matching the legacy submission path.
		if payload.ListenedAt != 0 {
			item.Snapshot.OriginalTime = payload.OriginalListenedAt
			item.ListenedAt = time.Unix(int64(payload.ListenedAt), 0)
		}
		batch.Items = append(batch.Items, item)
	}
	return batch, invalid
}
