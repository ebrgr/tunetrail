package feedback

import (
	"context"
	"encoding/json"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listenbrainz"
)

// FeedbackCatalog applies the wire metadata adapter outside the persistence layer.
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
