package webui

import (
	"fmt"

	"github.com/ebrgr/tunetrail/internal/listening"
)

// playingItem whitelists the public card fields, preferring this playback's metadata.
// Albums stay plain text, including releases that have no recorded listens yet.
func playingItem(slug string, playing listening.NowPlaying) Item {
	item := trackItem(slug, &playing.Track, 0)
	// A playback with submitted labels alone has no track page.
	if playing.Track.ID == 0 {
		item.URL = ""
	}
	// ISSUE-389: the release and duration rules live in listening, shared with the display route.
	album, duration := playing.DisplayInfo()
	item.Album = album
	if duration > 0 {
		item.Duration = fmt.Sprintf("%d:%02d", duration/60, duration%60)
	}
	return item
}
