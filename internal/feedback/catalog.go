package feedback

import (
	"context"
	"encoding/json"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
)

// FeedbackCatalog applies the wire metadata adapter outside the persistence layer.
// It projects everything the profile heard: no request uses it since #67, and tests
// compare the targeted reads with it.
func FeedbackCatalog(ctx context.Context, store interface {
	FeedbackCatalog(context.Context) ([]db.FeedbackTrack, error)
}) ([]db.FeedbackTrack, error) {
	catalog, err := store.FeedbackCatalog(ctx)
	if err != nil {
		return nil, err
	}
	return withMSIDs(catalog)
}

// FeedbackTracks is FeedbackCatalog for known occurrences, such as those on one page.
func FeedbackTracks(ctx context.Context, store interface {
	FeedbackTracks(context.Context, []int32) ([]db.FeedbackTrack, error)
}, occurrences []int32) ([]db.FeedbackTrack, error) {
	catalog, err := store.FeedbackTracks(ctx, occurrences)
	if err != nil {
		return nil, err
	}
	return withMSIDs(catalog)
}

// Matches reports whether a stored preference names a heard recording, without
// treating missing identities as equal.
func Matches(f db.RecordingFeedback, t db.FeedbackTrack) bool {
	return f.RecordingMBID != "" && f.RecordingMBID == t.RecordingMBID || f.RecordingMSID != "" && f.RecordingMSID == t.RecordingMSID
}

// EntryTracks returns, in catalog order, the heard recordings that the given
// preferences can match, with their metadata (#67). Callers pass only the entries they
// show: the first match of an entry here is its first match in the whole catalog.
func EntryTracks(ctx context.Context, store db.RecordingFeedbackReader, entries []db.RecordingFeedback) ([]db.FeedbackTrack, error) {
	var mbids, msids []string
	for _, f := range entries {
		// An empty identity would match unmapped recordings, and any MSID costs a history scan.
		if f.RecordingMBID != "" {
			mbids = append(mbids, f.RecordingMBID)
		}
		if f.RecordingMSID != "" {
			msids = append(msids, f.RecordingMSID)
		}
	}
	if len(mbids)+len(msids) == 0 {
		return nil, nil
	}
	return store.FeedbackRecordingTracks(ctx, mbids, msids, true, listenbrainz.DeriveRecordingMSID)
}

// withMSIDs derives the portable identity of each entry from its wire metadata.
func withMSIDs(catalog []db.FeedbackTrack) ([]db.FeedbackTrack, error) {
	for i := range catalog {
		raw, err := json.Marshal(catalog[i].Metadata)
		if err != nil {
			return nil, err
		}
		var meta listenbrainz.LbzTrackMeta
		if err = json.Unmarshal(raw, &meta); err != nil {
			return nil, err
		}
		catalog[i].RecordingMSID = listenbrainz.RecordingMSID(meta.RecordingMSIDInput()).String()
	}
	return catalog, nil
}
