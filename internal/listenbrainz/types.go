// Package listenbrainz contains shared ListenBrainz payload types.
package listenbrainz

import "encoding/json"

type LbzSubmitListenPayload struct {
	OriginalListenedAt string       `json:"-"`
	ListenedAt         UnixSeconds  `json:"listened_at,omitempty"`
	TrackMeta          LbzTrackMeta `json:"track_metadata"`
}

// UnmarshalJSON preserves the original numeric spelling alongside the compatible seconds value.
func (p *LbzSubmitListenPayload) UnmarshalJSON(data []byte) error {
	type payload LbzSubmitListenPayload
	var value struct {
		*payload
		Raw json.RawMessage `json:"listened_at"`
	}
	value.payload = (*payload)(p)
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if len(value.Raw) == 0 || string(value.Raw) == "null" {
		return nil
	}
	if err := json.Unmarshal(value.Raw, &p.ListenedAt); err != nil {
		return err
	}
	p.OriginalListenedAt = string(value.Raw)
	return nil
}

// LbzTrackMeta always writes additional_info, even when empty; omitzero would change the output (#92).
type LbzTrackMeta struct {
	ReleasePresent bool              `json:"-"`
	ArtistName     string            `json:"artist_name"` // required
	TrackName      string            `json:"track_name"`  // required
	ReleaseName    string            `json:"release_name,omitempty"`
	MBIDMapping    LbzMBIDMapping    `json:"mbid_mapping"`
	AdditionalInfo LbzAdditionalInfo `json:"additional_info"`
}
type LbzArtist struct {
	ArtistMBID string `json:"artist_mbid"`
	ArtistName string `json:"artist_credit_name"`
}
type LbzMBIDMapping struct {
	ReleaseMBID   string      `json:"release_mbid"`
	RecordingMBID string      `json:"recording_mbid"`
	ArtistMBIDs   []string    `json:"artist_mbids"`
	Artists       []LbzArtist `json:"artists"`
}

type LbzAdditionalInfo struct {
	OriginURL                string          `json:"origin_url,omitempty"`
	OriginalSubmissionClient string          `json:"original_submission_client,omitempty"`
	MusicServiceName         string          `json:"music_service_name,omitempty"`
	MusicService             string          `json:"music_service,omitempty"` // Declared service, distinct from the submitting client.
	TrackMBID                string          `json:"track_mbid,omitempty"`
	DiscNumber               json.RawMessage `json:"discnumber,omitempty"`
	TrackNumber              json.RawMessage `json:"tracknumber,omitempty"`
	MBIDSource               string          `json:"mbid_source,omitempty"`
	MBIDDeclaredAt           string          `json:"mbid_declared_at,omitempty"`
	MediaPlayer              string          `json:"media_player,omitempty"`
	SubmissionClient         string          `json:"submission_client,omitempty"`
	SubmissionClientVersion  string          `json:"submission_client_version,omitempty"`
	ReleaseMBID              string          `json:"release_mbid,omitempty"`
	ReleaseGroupMBID         string          `json:"release_group_mbid,omitempty"`
	ArtistMBIDs              []string        `json:"artist_mbids,omitempty"`
	ArtistNames              []string        `json:"artist_names,omitempty"`
	SpotifyArtistIDs         optionalStrings `json:"spotify_artist_ids,omitempty"`
	RecordingMBID            string          `json:"recording_mbid,omitempty"`
	DurationPlayed           json.RawMessage `json:"duration_played,omitempty"`
	DurationPlayedMs         json.RawMessage `json:"duration_played_ms,omitempty"`
	DurationMs               int32           `json:"duration_ms,omitempty"`
	Duration                 int32           `json:"duration,omitempty"`
	Tags                     []string        `json:"tags,omitempty"`
	AlbumArtist              string          `json:"albumartist,omitempty"`
}

// UnmarshalJSON retains release presence so empty and absent releases have distinct derived MSIDs.
func (m *LbzTrackMeta) UnmarshalJSON(data []byte) error {
	type metadata LbzTrackMeta
	var value metadata
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*m = LbzTrackMeta(value)
	raw, ok := fields["release_name"]
	m.ReleasePresent = ok && string(raw) != "null"
	return nil
}

// RecordingMSIDInput adapts validated ListenBrainz metadata without persisting now-playing events.
func (m LbzTrackMeta) RecordingMSIDInput() MSIDInput {
	input := MSIDInput{Recording: m.TrackName, ArtistCredit: m.ArtistName}
	if m.ReleasePresent || m.ReleaseName != "" {
		input.Release = &m.ReleaseName
	}
	raw := m.AdditionalInfo.TrackNumber
	if len(raw) > 0 && string(raw) != "null" {
		var number string
		if json.Unmarshal(raw, &number) != nil {
			number = string(raw)
		}
		input.TrackNumber = &number
	}
	if m.AdditionalInfo.Duration != 0 {
		n := int64(m.AdditionalInfo.Duration)
		input.Duration = &n
	} else if m.AdditionalInfo.DurationMs != 0 {
		n := int64(m.AdditionalInfo.DurationMs / 1000)
		input.Duration = &n
	}
	return input
}

// DeriveRecordingMSID computes the recording MSID of wire track_metadata exactly
// like the history endpoint does: the same JSON adapter and normalization. History
// reads and delete-listen matching both call it, so they can never diverge
// (ISSUE-353).
func DeriveRecordingMSID(meta map[string]any) (string, error) {
	raw, err := json.Marshal(meta)
	if err != nil {
		return "", err
	}
	var wire LbzTrackMeta
	if err = json.Unmarshal(raw, &wire); err != nil {
		return "", err
	}
	return RecordingMSID(wire.RecordingMSIDInput()).String(), nil
}
