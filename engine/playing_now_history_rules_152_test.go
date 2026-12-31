package engine

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/mbz"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Fictional MusicBrainz identifiers of the comparison.
const (
	artistA152    = "a0000000-0000-4000-8000-000000000152"
	artistB152    = "b0000000-0000-4000-8000-000000000152"
	releaseX152   = "c0000000-0000-4000-8000-000000000152"
	releaseY152   = "d0000000-0000-4000-8000-000000000152"
	recording152  = "e0000000-0000-4000-8000-000000000152"
	recording2152 = "f0000000-0000-4000-8000-000000000152"
	track152      = "a1000000-0000-4000-8000-000000000152"
	track2152     = "a2000000-0000-4000-8000-000000000152"
)

// meta152 builds a track_metadata object; extra holds more fields, starting with a comma.
func meta152(artist, title, album, extra string) string {
	release := ""
	if album != "" {
		release = fmt.Sprintf(`,"release_name":%q`, album)
	}
	return fmt.Sprintf(`{"artist_name":%q,"track_name":%q%s%s}`, artist, title, release, extra)
}

func info152(fields string) string { return `,"additional_info":{` + fields + `}` }

// release152 is a one-disc MusicBrainz release.
func release152(id, title string, tracks ...mbz.MusicBrainzReleaseTrack) *mbz.MusicBrainzRelease {
	return &mbz.MusicBrainzRelease{ID: id, Title: title, Media: []mbz.MusicBrainzMedium{{Position: 1, Tracks: tracks}}}
}

func releaseTrack152(id, title, recording string, position int) mbz.MusicBrainzReleaseTrack {
	track := mbz.MusicBrainzReleaseTrack{ID: id, Title: title, Position: position}
	track.Recording.ID = recording
	return track
}

func submit152(t *testing.T, a *profileTestApp, kind, meta string, at int64) {
	t.Helper()
	stamp := ""
	if kind != "playing_now" {
		stamp = fmt.Sprintf(`"listened_at":%d,`, at)
	}
	body := fmt.Sprintf(`{"listen_type":%q,"payload":[{%s"track_metadata":%s}]}`, kind, stamp, meta)
	w := a.request(http.MethodPost, "/apis/listenbrainz/1/submit-listens", body, "first-key", false)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	if kind == "playing_now" {
		a.settlePlayback(t)
	} else {
		resolveFixtureHistory(t, a)
	}
}

// catalog152 describes every track with its album, position, credits and MusicBrainz IDs, and counts the shared
// entries. Artist IDs stay out: the background step of a notice confirms them on purpose.
func catalog152(t *testing.T, a *profileTestApp) []string {
	t.Helper()
	var tracks string
	require.NoError(t, a.store.QueryRow(`SELECT coalesce(group_concat(coalesce(o.presented_title,(SELECT alias FROM track_aliases WHERE track_id=o.id AND is_primary=1),'')
		||' | '||coalesce((SELECT alias FROM release_aliases WHERE release_id=o.release_id AND is_primary=1),'no album')
		||' | '||coalesce(o.disc_number,0)||'.'||coalesce(o.track_number,0)
		||' | '||coalesce((SELECT group_concat(name,' + ') FROM (
			SELECT aa.alias AS name FROM artist_tracks at JOIN artist_aliases aa ON aa.artist_id=at.artist_id AND aa.is_primary=1
			WHERE at.track_id=o.id UNION ALL SELECT oc.name||CASE WHEN oc.artist_id IS NULL THEN '?' ELSE '' END
			FROM occurrence_credits oc WHERE oc.occurrence_id=o.id ORDER BY 1)),'')
		||' | '||coalesce((SELECT musicbrainz_id FROM releases WHERE id=o.release_id),'no release ID')
		||' | '||(SELECT coalesce(musicbrainz_id,'no recording ID')||' '||coalesce(mbid_source,'') FROM recordings WHERE id=o.recording_id),char(10)),'') FROM occurrences o`).Scan(&tracks))
	lines := strings.Split(tracks, "\n")
	slices.Sort(lines)
	for _, table := range []string{"artists", "releases", "occurrences", "recordings", "listens"} {
		n, err := a.store.Count("SELECT count(*) FROM " + table)
		require.NoError(t, err)
		lines = append(lines, fmt.Sprintf("%s: %d", table, n))
	}
	n, err := a.store.Count("SELECT count(*) FROM ingest_events WHERE state<>'accepted'")
	require.NoError(t, err)
	return append(lines, fmt.Sprintf("held listens: %d", n))
}

// lastListen152 returns the track of the newest listen, or zero when it is held for review.
func lastListen152(t *testing.T, a *profileTestApp, at int64) int32 {
	t.Helper()
	var id int32
	require.NoError(t, a.store.QueryRow("SELECT coalesce((SELECT track_id FROM listens WHERE listened_at=?),0)", at).Scan(&id))
	return id
}

type row152 struct {
	name    string
	setup   func(*testing.T, *profileTestApp)
	seed    []string // Earlier listens.
	meta    string   // The submission sent through both paths.
	then    string   // A later listen with other metadata.
	answers *mbz.MbzMockCaller
	held    bool // The history leaves the listen pending.
}

// rows152 holds the 14 differences found by #107 and the cases that must stay equal.
func rows152() []row152 {
	normal := meta152("Host", "Song", "Album", "")
	artists := func(names ...string) func(*testing.T, *profileTestApp) {
		return func(t *testing.T, a *profileTestApp) {
			for _, name := range names {
				_, err := a.store.SaveArtist(t.Context(), db.SaveArtistOpts{Name: name})
				require.NoError(t, err)
			}
		}
	}
	// stored creates "Host", "Album" and "Song" with the given identifiers, as an earlier version may have.
	stored := func(release, recording string) func(*testing.T, *profileTestApp) {
		return func(t *testing.T, a *profileTestApp) {
			artist, err := a.store.SaveArtist(t.Context(), db.SaveArtistOpts{Name: "Host"})
			require.NoError(t, err)
			album := db.SaveAlbumOpts{Title: "Album", ArtistIDs: []int32{artist.ID}}
			if release != "" {
				album.MusicBrainzID = uuid.MustParse(release)
			}
			saved, err := a.store.SaveAlbum(t.Context(), album)
			require.NoError(t, err)
			track := db.SaveTrackOpts{Title: "Song", AlbumID: saved.ID, ArtistIDs: []int32{artist.ID}}
			if recording != "" {
				track.RecordingMbzID = uuid.MustParse(recording)
			}
			_, err = a.store.SaveTrack(t.Context(), track)
			require.NoError(t, err)
		}
	}
	return []row152{
		{name: "01 guest in title", meta: meta152("Host", "Song (feat. Guest)", "Album", "")},
		{name: "02 guest in artist name", meta: meta152("Host feat. Guest", "Song", "Album", "")},
		{name: "03 configured separator", meta: meta152("Host · Guest", "Song", "Album", "")},
		{name: "04 title case", seed: []string{normal}, meta: meta152("Host", "SONG", "Album", "")},
		{name: "04 artist case", seed: []string{normal}, meta: meta152("HOST", "Song", "Album", "")},
		{name: "04 album case", seed: []string{normal}, meta: meta152("Host", "Song", "ALBUM", "")},
		{name: "04 new track with other case", seed: []string{normal}, meta: meta152("HOST", "Next", "ALBUM", "")},
		{name: "05 no album", meta: meta152("Host", "Song", "", "")},
		{name: "05 no album with recording ID", meta: meta152("Host", "Song", "", info152(`"recording_mbid":"`+recording152+`"`))},
		{name: "06 metadata rule", seed: []string{normal}, meta: meta152("Host", "Song - Remastered", "Album", ""),
			setup: func(t *testing.T, a *profileTestApp) {
				rule, err := a.store.SaveMetadataRule(t.Context(), ingest.Rule{Field: ingest.FieldTitle, Operation: ingest.RemoveSuffix, Pattern: " - Remastered"})
				require.NoError(t, err)
				require.NoError(t, a.store.SetMetadataRuleActive(t.Context(), rule.ID, rule.Revision, true))
			}},
		{name: "07 disc number", seed: []string{meta152("Host", "Intro", "Album", info152(`"discnumber":1,"tracknumber":1`))},
			meta: meta152("Host", "Intro", "Album", info152(`"discnumber":2,"tracknumber":1`))},
		{name: "08 namesake artists", setup: artists("Host", "Host"), meta: normal, held: true},
		{name: "09 artists only in the mapping", meta: meta152("Host & Guest", "Song", "Album",
			`,"mbid_mapping":{"artists":[{"artist_mbid":"`+artistA152+`","artist_credit_name":"Host"},{"artist_mbid":"`+artistB152+`","artist_credit_name":"Guest"}]}`)},
		{name: "10 recording known from another album", setup: stored("", recording152),
			meta: meta152("Host", "Song", "Compilation", info152(`"recording_mbid":"`+recording152+`"`))},
		{name: "11 stored release ID with another title", setup: stored(releaseX152, ""),
			meta: meta152("Host", "Song", "Other Title", info152(`"release_mbid":"`+releaseX152+`"`))},
		{name: "12 unconfirmed release ID", meta: meta152("Host", "Song", "Album", info152(`"release_mbid":"`+releaseX152+`"`)),
			then: meta152("Host", "Song", "Album", info152(`"release_mbid":"`+releaseY152+`"`)),
			answers: &mbz.MbzMockCaller{Releases: map[uuid.UUID]*mbz.MusicBrainzRelease{
				uuid.MustParse(releaseY152): release152(releaseY152, "Album", releaseTrack152(track152, "Song", recording152, 1))}}},
		{name: "13 secondary name from the own import", seed: []string{normal}, meta: meta152("Host", "Song", "Imported Name", ""),
			setup: func(t *testing.T, a *profileTestApp) {
				stored("", "")(t, a)
				require.NoError(t, a.store.SaveAlbumAliases(db.WithImportedCatalog(t.Context(), 1), 1, []string{"Imported Name"}, "User"))
			}},
		{name: "14 conflicting unvalidated recording ID", setup: stored("", recording152),
			meta: meta152("Host", "Song", "Album", info152(`"recording_mbid":"`+recording2152+`"`))},

		{name: "explicit artist list", meta: meta152("Host feat. Guest", "Song", "Album", info152(`"artist_names":["Host","Guest"]`))},
		{name: "confirmed release", meta: meta152("Host", "Song", "Album", info152(`"release_mbid":"`+releaseX152+`","recording_mbid":"`+recording152+`"`)),
			answers: &mbz.MbzMockCaller{Releases: map[uuid.UUID]*mbz.MusicBrainzRelease{
				uuid.MustParse(releaseX152): release152(releaseX152, "Album", releaseTrack152(track152, "Song", recording152, 1))}}},
		{name: "contradicted recording", meta: meta152("Host", "Song", "Album", info152(`"release_mbid":"`+releaseX152+`","recording_mbid":"`+recording2152+`"`)),
			answers: &mbz.MbzMockCaller{
				Releases: map[uuid.UUID]*mbz.MusicBrainzRelease{
					uuid.MustParse(releaseX152): release152(releaseX152, "Album", releaseTrack152(track152, "Song", recording152, 1))},
				Tracks: map[uuid.UUID]*mbz.MusicBrainzTrack{uuid.MustParse(recording2152): {ID: recording2152, Title: "Song"}}},
			held: true},
		{name: "contradicted recording of a stored track", setup: stored("", ""),
			meta: meta152("Host", "Song", "Album", info152(`"release_mbid":"`+releaseX152+`","recording_mbid":"`+recording2152+`"`)),
			answers: &mbz.MbzMockCaller{
				Releases: map[uuid.UUID]*mbz.MusicBrainzRelease{
					uuid.MustParse(releaseX152): release152(releaseX152, "Album", releaseTrack152(track152, "Song", recording152, 1))},
				Tracks: map[uuid.UUID]*mbz.MusicBrainzTrack{uuid.MustParse(recording2152): {ID: recording2152, Title: "Song"}}},
			held: true},
		{name: "release track ID", meta: meta152("Host", "Intro", "Album", info152(`"release_mbid":"`+releaseX152+`","track_mbid":"`+track2152+`"`)),
			seed: []string{meta152("Host", "Intro", "Album", info152(`"release_mbid":"`+releaseX152+`","track_mbid":"`+track152+`"`))},
			answers: &mbz.MbzMockCaller{Releases: map[uuid.UUID]*mbz.MusicBrainzRelease{
				uuid.MustParse(releaseX152): release152(releaseX152, "Album",
					releaseTrack152(track152, "Intro", recording152, 1), releaseTrack152(track2152, "Intro", recording2152, 2))}}},
	}
}

// TestPlayingNowFollowsHistory152 sends each row through the real endpoint in three orders. The catalog
// must end as if only the listens had arrived, and the notice must show the track of its listen.
func TestPlayingNowFollowsHistory152(t *testing.T) {
	const base int64 = 1700000000
	run := func(t *testing.T, row row152, order string, notices bool) (*profileTestApp, []string) {
		var caller mbz.MusicBrainzCaller = &mbz.MbzErrorCaller{}
		if row.answers != nil {
			caller = row.answers
		}
		a := newProfileTestAppWith(t, caller)
		if row.setup != nil {
			row.setup(t, a)
		}
		at := base
		for _, meta := range row.seed {
			submit152(t, a, "single", meta, at)
			at += 500
		}
		var shown, heard []int32
		for _, step := range order {
			if step == 'N' {
				if notices {
					// A repeat of the live playback would be ignored, so each notice starts a new one.
					listening.ClearNowPlaying(1, "")
					submit152(t, a, "playing_now", row.meta, 0)
					playing := playingState333(t, a, 1)
					require.Equal(t, true, playing["currently_playing"])
					shown = append(shown, int32(playing["track"].(map[string]any)["id"].(float64)))
				}
				continue
			}
			submit152(t, a, "single", row.meta, at)
			heard = append(heard, lastListen152(t, a, at))
			at += 500
		}
		if row.then != "" {
			submit152(t, a, "single", row.then, at)
		}
		if row.held {
			for _, id := range heard {
				require.Zero(t, id, "the history holds this listen")
			}
		}
		for _, id := range shown {
			require.Equal(t, heard[0], id, "the notice shows the track of its listen")
		}
		return a, catalog152(t, a)
	}
	for _, row := range rows152() {
		t.Run(row.name, func(t *testing.T) {
			for _, order := range []string{"NL", "LN", "LNL"} {
				t.Run(order, func(t *testing.T) {
					_, want := run(t, row, order, false)
					_, got := run(t, row, order, true)
					require.Equal(t, strings.Join(want, "\n"), strings.Join(got, "\n"))
				})
			}
		})
	}
}

// TestPlayingTrackWithoutAlbumPage152 shows a track without an album: the page names it and has no link to
// an album or artist that does not exist.
func TestPlayingTrackWithoutAlbumPage152(t *testing.T) {
	a := newProfileTestApp(t)
	submit152(t, a, "playing_now", meta152("Lone Artist", "Loose Song", "", ""), 0)
	require.NotZero(t, playingState333(t, a, 1)["track"].(map[string]any)["id"])
	w := a.request(http.MethodGet, "/default?tz=UTC", "", "", true)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	page := w.Body.String()
	require.Contains(t, page, "Loose Song")
	require.Contains(t, page, "Lone Artist")
	for _, link := range []string{"/album/0", "/artist/0", "/track/0"} {
		require.NotContains(t, page, link)
	}
}

// tables152 counts the rows of the tables that a notice must not touch.
func tables152(t *testing.T, a *profileTestApp) map[string]int {
	t.Helper()
	var names string
	require.NoError(t, a.store.QueryRow(`SELECT group_concat(name) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'
		AND name NOT IN ('artists','artist_aliases','releases','release_aliases','artist_releases','tracks','track_aliases',
			'artist_tracks','recordings','occurrences','occurrence_credits')`).Scan(&names))
	counts := map[string]int{}
	for name := range strings.SplitSeq(names, ",") {
		n, err := a.store.Count(fmt.Sprintf("SELECT count(*) FROM %q", name))
		require.NoError(t, err)
		counts[name] = n
	}
	require.Contains(t, counts, "listens")
	require.Contains(t, counts, "ingest_events")
	return counts
}

// TestPlayingNowEndpointWritesOnlyTheCatalog152 runs the request and the whole background step, with IDs,
// titles, artist names and a length from MusicBrainz, and finds no row outside the catalog.
func TestPlayingNowEndpointWritesOnlyTheCatalog152(t *testing.T) {
	const group = "a3000000-0000-4000-8000-000000000152"
	a := newProfileTestAppWith(t, &mbz.MbzMockCaller{
		Releases: map[uuid.UUID]*mbz.MusicBrainzRelease{
			uuid.MustParse(releaseX152): release152(releaseX152, "Album", releaseTrack152(track152, "Song", recording152, 1))},
		ReleaseGroups: map[uuid.UUID]*mbz.MusicBrainzReleaseGroup{uuid.MustParse(group): {Releases: []mbz.MusicBrainzRelease{{Title: "Album"}, {Title: "Album (Deluxe)"}}}},
		Artists:       map[uuid.UUID]*mbz.MusicBrainzArtist{uuid.MustParse(artistA152): {Name: "Host"}},
		Tracks:        map[uuid.UUID]*mbz.MusicBrainzTrack{uuid.MustParse(recording152): {ID: recording152, Title: "Song", LengthMs: 180000}},
	})
	before := tables152(t, a)
	submit152(t, a, "playing_now", meta152("Host", "Song", "Album", info152(`"release_mbid":"`+releaseX152+`","recording_mbid":"`+recording152+
		`","release_group_mbid":"`+group+`","artist_mbids":["`+artistA152+`"]`)), 0)
	require.Equal(t, before, tables152(t, a))
	// The background step did run to its end.
	for _, check := range []string{
		"SELECT count(*) FROM artists WHERE musicbrainz_id='" + artistA152 + "'",
		"SELECT count(*) FROM release_aliases WHERE alias='Album (Deluxe)'",
		"SELECT count(*) FROM tracks WHERE duration=180",
	} {
		n, err := a.store.Count(check)
		require.NoError(t, err)
		require.Equal(t, 1, n, check)
	}
	// Known limit, accepted for these names: a later listen that only names another title of the release
	// group finds the album of the notice, while a history without the notice would add a second album.
	submit152(t, a, "single", meta152("Host", "Bonus", "Album (Deluxe)", ""), 1700000000)
	albums, err := a.store.Count("SELECT count(*) FROM releases")
	require.NoError(t, err)
	require.Equal(t, 1, albums)
}
