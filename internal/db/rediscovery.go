package db

import (
	"time"

	"github.com/ebrgr/tunetrail/internal/models"
)

// RediscoveryMonths is the fixed pause after which a much played recording is suggested again.
const RediscoveryMonths = 6

// Rediscovery is the "worth rediscovering" list of one profile (ISSUE-301). Pending means the
// first background scan has not finished yet.
type Rediscovery struct {
	Pending bool
	Items   []RediscoveryItem
	// Artists lists the much played artists not heard since the cutoff (ISSUE-368). It stays
	// empty while the profile has no listen in the last RediscoveryActiveDays.
	Artists []RediscoveryArtist
}

// RediscoveryActiveDays is how recent a listen of the profile must be for an artist to count as
// vanished: a profile that stopped listening altogether did not lose any artist (ISSUE-368).
const RediscoveryActiveDays = 30

// RediscoveryArtist is one artist with every dated play the profile has of it.
type RediscoveryArtist struct {
	Artist     models.Artist
	Plays      int64
	LastListen time.Time
	// Listens holds the Unix seconds of every dated play, oldest first, so that the page can
	// draw the monthly series and find the busiest 30 days in its own time zone.
	Listens []int64
}

// RediscoveryItem is one recording, linked through an occurrence the profile has heard.
type RediscoveryItem struct {
	Track      models.Track
	Plays      int64
	LastListen time.Time
}

// RediscoveryCutoff is the start of the civil day six calendar months before now, in now's
// location. The day is clamped to the target month (31 August gives 28 or 29 February), and a
// recording is eligible only when its last play is strictly before the returned instant.
func RediscoveryCutoff(now time.Time) time.Time {
	year, month, day := now.Date()
	first := time.Date(year, month-RediscoveryMonths, 1, 12, 0, 0, 0, now.Location())
	last := time.Date(first.Year(), first.Month()+1, 0, 12, 0, 0, 0, now.Location()).Day()
	return CivilDayStart(time.Date(first.Year(), first.Month(), min(day, last), 12, 0, 0, 0, now.Location()))
}
