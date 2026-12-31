package db

import "github.com/google/uuid"

// PlaybackResolution is the track of a playing-now notice, with what its creation left to look up (#152).
type PlaybackResolution struct {
	TrackID    int32
	NewArtists []int32 // Created with the track, without a photo.
	NewAlbum   int32   // Created with the track, without a cover; zero for an existing or missing album.
	// ReleaseConfirmed reports that MusicBrainz confirmed the declared release of the new album.
	ReleaseConfirmed   bool
	UnconfirmedArtists []UnconfirmedArtist
}

// UnconfirmedArtist is a credited artist without a MusicBrainz ID, and the ID that the player declared.
type UnconfirmedArtist struct {
	ID            int32
	Name          string
	MusicBrainzID uuid.UUID
}
