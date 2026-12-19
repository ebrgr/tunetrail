package engine

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/stretchr/testify/require"
)

const (
	archivePath103 = "/apis/tunetrail/v1/profiles/default/"
	cover103       = "https://images.example.org/cover.jpg"
)

// sourceApp103 holds one listen with descriptive values on the track, album and artist.
func sourceApp103(t *testing.T) *profileTestApp {
	t.Helper()
	a := newProfileTestApp(t)
	for _, statement := range []string{
		`INSERT INTO artists(id,image,image_source) VALUES(1,'11111111-1111-4111-8111-111111111111','` + cover103 + `')`,
		`INSERT INTO artist_aliases VALUES(1,'Artist','Canonical',1)`,
		`INSERT INTO releases(id,image,image_source) VALUES(1,'22222222-2222-4222-8222-222222222222','User Upload')`,
		`INSERT INTO release_aliases VALUES(1,'Album','Canonical',1)`,
		`INSERT INTO artist_releases VALUES(1,1,1)`,
		`INSERT INTO tracks(id,release_id,duration) VALUES(1,1,180)`,
		`INSERT INTO artist_tracks VALUES(1,1,1)`,
		`INSERT INTO track_aliases VALUES(1,'Song','Canonical',1)`,
		`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,1,1700000000,'first')`,
		`INSERT INTO metadata_sources(id,source,instance) VALUES(901,'navidrome-subsonic','private-instance-a'),
			(902,'navidrome-subsonic','private-instance-b'),(903,'manual','local')`,
		`INSERT INTO descriptive_metadata(profile_id,occurrence_id,source_id,kind,value,observed_at) VALUES
			(1,1,901,'genre','Rock','2026-01-02T00:00:00Z'),(1,1,902,'genre','Rock','2026-01-01T00:00:00Z'),
			(1,1,901,'isrc','XXAAA2600001','2026-01-01T00:00:00Z')`,
		`INSERT INTO descriptive_metadata(profile_id,release_id,source_id,kind,value,observed_at)
			VALUES(1,1,901,'release_date','1999-05-01','2026-01-01T00:00:00Z')`,
		`INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at) VALUES
			(1,1,903,'artist_origin_country','BR','2026-01-01T00:00:00Z'),(1,1,903,'tag','mine','2026-01-01T00:00:00Z')`,
	} {
		require.NoError(t, a.store.Exec(statement), statement)
	}
	return a
}

func export103(t *testing.T, a *profileTestApp, query string) ([]byte, export.KoitoExport) {
	t.Helper()
	w := a.request("GET", archivePath103+"export"+query, "", "", true)
	require.Equal(t, 200, w.Code, w.Body.String())
	var doc export.KoitoExport
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc))
	return w.Body.Bytes(), doc
}

func import103(t *testing.T, a *profileTestApp, data []byte, status int) {
	t.Helper()
	w := a.adminUpload(t, "POST", "/admin/profile/1/import", map[string]string{"format": "tunetrail"}, "file", "history.json", data, true)
	require.Equal(t, status, w.Code, w.Body.String())
}

func count103(t *testing.T, a *profileTestApp, query string) int {
	t.Helper()
	n, err := a.store.Count(query)
	require.NoError(t, err)
	return n
}

// TestArchiveMetadataRoundTrip103 exports a profile and restores it into a new installation.
func TestArchiveMetadataRoundTrip103(t *testing.T) {
	data, doc := export103(t, sourceApp103(t), "")
	require.Equal(t, export.ArchiveVersion, doc.Version)
	require.Len(t, doc.Listens, 1)
	listen := doc.Listens[0]
	// One source answering from two instances is one value, dated by its first observation.
	require.Equal(t, []models.DescriptiveObservation{
		{Kind: "genre", Value: "Rock", Source: "navidrome-subsonic", ObservedAt: "2026-01-01T00:00:00Z"},
		{Kind: "isrc", Value: "XXAAA2600001", Source: "navidrome-subsonic", ObservedAt: "2026-01-01T00:00:00Z"},
	}, listen.Track.Metadata)
	require.Len(t, listen.Album.Metadata, 1)
	require.Len(t, listen.Artists[0].Metadata, 2)
	require.NotContains(t, string(data), "private-instance")

	target := newProfileTestApp(t)
	import103(t, target, data, 303)
	const values = `SELECT count(*) FROM descriptive_metadata WHERE profile_id=1`
	require.Equal(t, 5, count103(t, target, values))
	_, restored := export103(t, target, "")
	require.Equal(t, listen.Track.Metadata, restored.Listens[0].Track.Metadata)
	require.Equal(t, listen.Album.Metadata, restored.Listens[0].Album.Metadata)
	require.Equal(t, listen.Artists[0].Metadata, restored.Listens[0].Artists[0].Metadata)
	// The public cover address is kept for download on first view; an upload has no address to keep.
	require.Equal(t, 1, count103(t, target, `SELECT count(*) FROM artists WHERE image IS NOT NULL AND image_source LIKE '`+cover103+`%'`))
	require.Zero(t, count103(t, target, `SELECT count(*) FROM releases WHERE image IS NOT NULL OR image_source IS NOT NULL`))

	import103(t, target, data, 303)
	require.Equal(t, 5, count103(t, target, values))
	require.Equal(t, 1, count103(t, target, `SELECT count(*) FROM listens WHERE profile_id=1`))
	require.Zero(t, count103(t, target, `SELECT count(*) FROM descriptive_metadata WHERE profile_id<>1`))

	// A later listen of the same items must not add to a manual field the profile already filled.
	doc.Listens[0].Identity.EventID = "second"
	doc.Listens[0].ListenedAt = doc.Listens[0].ListenedAt.AddDate(0, 0, 1)
	for i := range doc.Listens[0].Artists[0].Metadata {
		if v := &doc.Listens[0].Artists[0].Metadata[i]; v.Kind == "tag" {
			v.Value = "theirs"
		}
	}
	changed, err := json.Marshal(doc)
	require.NoError(t, err)
	import103(t, target, changed, 303)
	require.Equal(t, 2, count103(t, target, `SELECT count(*) FROM listens WHERE profile_id=1`))
	require.Equal(t, 5, count103(t, target, values))
	require.Zero(t, count103(t, target, `SELECT count(*) FROM descriptive_metadata WHERE value='theirs'`))
}

// TestArchiveVersions103 keeps version 2 without metadata, importable, and rejects invalid values.
func TestArchiveVersions103(t *testing.T) {
	source := sourceApp103(t)
	old, doc := export103(t, source, "?version=2")
	require.Equal(t, "2", doc.Version)
	require.NotContains(t, string(old), `"metadata"`)
	target := newProfileTestApp(t)
	import103(t, target, old, 303)
	require.Equal(t, 1, count103(t, target, `SELECT count(*) FROM listens WHERE profile_id=1`))
	require.Zero(t, count103(t, target, `SELECT count(*) FROM descriptive_metadata`))

	for name, change := range map[string]func(*models.DescriptiveObservation){
		"kind":   func(v *models.DescriptiveObservation) { v.Kind = "release_date" },
		"source": func(v *models.DescriptiveObservation) { v.Source = "Not A Source" },
		"value":  func(v *models.DescriptiveObservation) { v.Value = "  " },
		"time":   func(v *models.DescriptiveObservation) { v.ObservedAt = "yesterday" },
	} {
		t.Run(name, func(t *testing.T) {
			_, doc := export103(t, source, "")
			change(&doc.Listens[0].Track.Metadata[0])
			data, err := json.Marshal(doc)
			require.NoError(t, err)
			empty := newProfileTestApp(t)
			import103(t, empty, data, 400)
			require.Zero(t, count103(t, empty, `SELECT count(*) FROM listens`))
		})
	}
}

// TestArchiveKeepsCredentialsAtHome103 never exports, stores or fetches a credentialed cover address.
func TestArchiveKeepsCredentialsAtHome103(t *testing.T) {
	const secret = "https://music.example.org/rest/getCoverArt?u=owner&t=secret-token&s=secret-salt&id=al-1"
	source := sourceApp103(t)
	require.NoError(t, source.store.Exec(`UPDATE releases SET image_source=? WHERE id=1`, secret))
	require.NoError(t, source.store.Exec(`UPDATE artists SET image_source=? WHERE id=1`, secret))
	for _, query := range []string{"", "?version=2", "?version=1"} {
		data, _ := export103(t, source, query)
		require.NotContains(t, string(data), "secret", query)
		require.NotContains(t, string(data), "getCoverArt", query)
	}

	// An archive written by an earlier release still carries the address.
	_, doc := export103(t, source, "")
	doc.Listens[0].Album.ImageUrl = secret
	doc.Listens[0].Artists[0].ImageUrl = secret
	data, err := json.Marshal(doc)
	require.NoError(t, err)
	target := newProfileTestApp(t)
	import103(t, target, data, 303)
	require.Zero(t, count103(t, target, `SELECT (SELECT count(*) FROM artists WHERE image IS NOT NULL OR image_source IS NOT NULL)
		+(SELECT count(*) FROM releases WHERE image IS NOT NULL OR image_source IS NOT NULL)`))
}

// TestArchiveStandaloneAndOwnerMetadata103 restores a listen without an album through a profile
// owner's upload, keeping every value inside that profile.
func TestArchiveStandaloneAndOwnerMetadata103(t *testing.T) {
	source := sourceApp103(t)
	for _, statement := range []string{
		`INSERT INTO recordings(id,mbid_source) VALUES(50,'legacy_declared')`,
		`INSERT INTO occurrences(id,recording_id,presented_title) VALUES(50,50,'Loose')`,
		`INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) VALUES(50,0,'Artist',1)`,
		`DELETE FROM listens WHERE profile_id=1`,
		`INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(1,50,1700000100,'loose')`,
		`INSERT INTO descriptive_metadata(profile_id,artist_id,source_id,kind,value,observed_at)
			VALUES(1,1,901,'genre','Folk','2026-01-01T00:00:00Z')`,
	} {
		require.NoError(t, source.store.Exec(statement), statement)
	}
	data, doc := export103(t, source, "")
	require.Len(t, doc.Listens, 1)
	require.Nil(t, doc.Listens[0].Identity.ReleaseID)
	require.NotEmpty(t, doc.Listens[0].Artists[0].Metadata)

	target := newProfileTestApp(t)
	cookie, owner := owner160(t, target)
	actor := &profileTestApp{store: target.store, router: target.router, cookie: cookie}
	w := actor.adminUpload(t, "POST", fmt.Sprintf("/admin/profile/%d/import", owner.ID), map[string]string{"format": "tunetrail"}, "file", "history.json", data, true)
	require.Equal(t, 303, w.Code, w.Body.String())
	require.Equal(t, len(doc.Listens[0].Artists[0].Metadata), count103(t, target,
		fmt.Sprintf(`SELECT count(*) FROM descriptive_metadata WHERE profile_id=%d AND artist_id IS NOT NULL`, owner.ID)))
	require.Zero(t, count103(t, target, fmt.Sprintf(`SELECT count(*) FROM descriptive_metadata WHERE profile_id<>%d`, owner.ID)))
}
