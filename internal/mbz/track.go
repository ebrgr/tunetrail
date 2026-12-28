package mbz

import (
	"context"
	"fmt"
	"math"

	"github.com/google/uuid"
)

type MusicBrainzTrack struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	LengthMs int    `json:"length"`
}

// DurationSeconds returns the length in whole seconds, or 0 (unknown) when the answer has no length
// or one that the catalog cannot store (#91).
func (t *MusicBrainzTrack) DurationSeconds() int32 {
	seconds := t.LengthMs / 1000
	if seconds < 0 || seconds > math.MaxInt32 {
		return 0
	}
	return int32(seconds)
}

const recordingFmtStr = "%s/ws/2/recording/%s"

// Returns the artist name at index 0, and all primary aliases after.
func (c *MusicBrainzClient) GetTrack(ctx context.Context, id uuid.UUID) (*MusicBrainzTrack, error) {
	track := new(MusicBrainzTrack)
	err := c.getEntity(ctx, recordingFmtStr, id, track)
	if err != nil {
		return nil, fmt.Errorf("GetTrack: %w", err)
	}
	return track, nil
}
