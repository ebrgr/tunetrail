package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/enrichment"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// historyLibrary is a generated listening history and the two local servers that answer for it.
// It exists to count the requests of a historical enrichment pass (#85); nothing leaves the machine.
type historyLibrary struct {
	tracks  []historyTrack
	byTitle map[string]*historyTrack
	bySong  map[string]*historyTrack
	albums  map[string]*historyTrack // Any track of the album, by Navidrome album ID.
	byAlbum map[int][]*historyTrack  // The tracks of each album.
	artists map[string]*historyTrack // Any track of the artist, by Navidrome artist ID.
	byMBID  map[string]string        // MusicBrainz entity kind by ID.

	mu       sync.Mutex
	requests map[string]int
	total    int
	steps    int
}

type historyTrack struct {
	id, album, artist int
	// inLibrary says whether the Navidrome server has the album of this track.
	inLibrary bool
}

func (t historyTrack) title() string         { return fmt.Sprintf("Song %d", t.id) }
func (t historyTrack) albumTitle() string    { return fmt.Sprintf("Album %d", t.album) }
func (t historyTrack) artistName() string    { return fmt.Sprintf("Artist %d", t.artist) }
func (t historyTrack) songID() string        { return fmt.Sprintf("so-%d", t.id) }
func (t historyTrack) albumID() string       { return fmt.Sprintf("al-%d", t.album) }
func (t historyTrack) artistID() string      { return fmt.Sprintf("ar-%d", t.artist) }
func (t historyTrack) recordingMBID() string { return historyMBID("recording", t.id) }
func (t historyTrack) artistMBID() string    { return historyMBID("artist", t.artist) }
func (t historyTrack) albumMBID() string     { return historyMBID("release", t.album) }

// credit is the artist credit MusicBrainz gives for the track and for its album.
func (t historyTrack) credit() []map[string]any {
	return []map[string]any{{"name": t.artistName(), "artist": map[string]any{"id": t.artistMBID(), "name": t.artistName()}}}
}

func historyMBID(kind string, id int) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(kind+":"+strconv.Itoa(id))).String()
}

// newHistoryLibrary lays out albums the way the issue describes a real history: about two thirds of
// the albums are long and hold nine tenths of the tracks, and the rest have three tracks each. Track
// IDs are shuffled, because first listens do not arrive album by album. One album in five is missing
// from the Navidrome library, and one in seven of the others has no album ID in its tags. MusicBrainz
// does not know one artist in four, and has two editions with the same title for one album in three.
func newHistoryLibrary(tracks, albums int) *historyLibrary {
	lib := &historyLibrary{byTitle: map[string]*historyTrack{}, bySong: map[string]*historyTrack{}, albums: map[string]*historyTrack{}, byAlbum: map[int][]*historyTrack{},
		artists: map[string]*historyTrack{}, byMBID: map[string]string{}, requests: map[string]int{}}
	ids := rand.New(rand.NewSource(85)).Perm(tracks)
	short := albums - albums*68/100
	long := albums - short
	next := 0
	for album := 1; album <= albums && next < tracks; album++ {
		size := 3
		if album <= long {
			size = (tracks - short*3 - next + (long - album)) / (long - album + 1)
		}
		for i := 0; i < size && next < tracks; i++ {
			lib.tracks = append(lib.tracks, historyTrack{id: 1000 + ids[next], album: album, artist: 1 + (album-1)/3, inLibrary: album%5 != 0})
			next++
		}
	}
	for i := range lib.tracks {
		t := &lib.tracks[i]
		lib.byTitle[t.title()], lib.bySong[t.songID()] = t, t
		lib.albums[t.albumID()], lib.artists[t.artistID()] = t, t
		lib.byAlbum[t.album] = append(lib.byAlbum[t.album], t)
		lib.byMBID[t.recordingMBID()], lib.byMBID[t.artistMBID()], lib.byMBID[t.albumMBID()] = "recording", "artist", "release"
	}
	return lib
}

// seed writes the catalog and one profile's listens directly, as an import would leave them.
func (lib *historyLibrary) seed(t *testing.T, s *Sqlite, listens int) {
	t.Helper()
	tx, err := s.db.BeginTx(t.Context(), nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	exec := func(query string, args ...any) {
		_, err := tx.ExecContext(t.Context(), query, args...)
		require.NoError(t, err)
	}
	exec(`DELETE FROM listens`)
	albums, artists := map[int]bool{}, map[int]bool{}
	for _, track := range lib.tracks {
		if !artists[track.artist] {
			artists[track.artist] = true
			exec(`INSERT INTO artists(id) VALUES(?)`, 1000+track.artist)
			exec(`INSERT INTO artist_aliases VALUES(?,?,'fixture',1)`, 1000+track.artist, track.artistName())
		}
		if !albums[track.album] {
			albums[track.album] = true
			exec(`INSERT INTO releases(id) VALUES(?)`, 1000+track.album)
			exec(`INSERT INTO release_aliases VALUES(?,?,'fixture',1)`, 1000+track.album, track.albumTitle())
			exec(`INSERT INTO artist_releases VALUES(?,?,1)`, 1000+track.artist, 1000+track.album)
		}
		exec(`INSERT INTO tracks(id,release_id,duration) VALUES(?,?,200)`, track.id, 1000+track.album)
		exec(`INSERT INTO track_aliases VALUES(?,?,'fixture',1)`, track.id, track.title())
		exec(`INSERT INTO artist_tracks VALUES(?,?,1)`, 1000+track.artist, track.id)
	}
	for i := range listens {
		exec(`INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES(1,?,?,'lastfm_import')`, lib.tracks[i%len(lib.tracks)].id, 1700000000+i*200)
	}
	require.NoError(t, tx.Commit())
}

// count records one request; the pass is estimated at one second per request and per step.
func (lib *historyLibrary) count(name string) {
	lib.mu.Lock()
	defer lib.mu.Unlock()
	lib.requests[name]++
	lib.total++
}

// navidrome answers the four Subsonic endpoints the provider uses. Songs carry their recording ID;
// the artist ID is only in getArtist, and one artist in four has none there.
func (lib *historyLibrary) navidrome(w http.ResponseWriter, r *http.Request) {
	endpoint := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	lib.count("navidrome " + endpoint)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	song := func(t *historyTrack) map[string]any {
		return map[string]any{"id": t.songID(), "title": t.title(), "artist": t.artistName(), "artistId": t.artistID(), "album": t.albumTitle(),
			"albumId": t.albumID(), "duration": 200, "mediaType": "song", "musicBrainzId": t.recordingMBID(),
			"artists": []map[string]any{{"id": t.artistID(), "name": t.artistName()}}, "genres": []map[string]any{{"name": "Rock"}}, "year": 2001}
	}
	body := map[string]any{"status": "ok"}
	switch endpoint {
	case "search3":
		songs := []map[string]any{}
		if t := lib.byTitle[r.Form.Get("query")]; t != nil && t.inLibrary {
			songs = append(songs, song(t))
		}
		body["searchResult3"] = map[string]any{"song": songs}
	case "getSong":
		if t := lib.bySong[r.Form.Get("id")]; t != nil {
			body["song"] = song(t)
		}
	case "getAlbum":
		if t := lib.albums[r.Form.Get("id")]; t != nil {
			album := map[string]any{"id": t.albumID(), "name": t.albumTitle(), "genres": []map[string]any{{"name": "Rock"}}, "releaseDate": map[string]any{"year": 2001}}
			if t.album%7 != 0 {
				album["musicBrainzId"] = t.albumMBID()
			}
			body["album"] = album
		}
	case "getArtist":
		if t := lib.artists[r.Form.Get("id")]; t != nil {
			artist := map[string]any{"id": t.artistID(), "name": t.artistName()}
			if t.artist%4 != 0 {
				artist["musicBrainzId"] = t.artistMBID()
			}
			body["artist"] = artist
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"subsonic-response": body})
}

var historyRecordingQuery = regexp.MustCompile(`^recording:"(.*)" AND artist:"`)
var historyReleaseQuery = regexp.MustCompile(`^release:"Album (\d+)" AND artist:"`)

// musicBrainz answers the recording and release searches and the lookups by ID. A release comes
// with its track list, as the real server sends it when asked for the recordings.
func (lib *historyLibrary) musicBrainz(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/ws/2/"), "/")
	if len(parts) == 1 {
		lib.count("musicbrainz " + parts[0] + " search")
		if parts[0] == "release" {
			releases := []map[string]any{}
			album := 0
			if m := historyReleaseQuery.FindStringSubmatch(r.URL.Query().Get("query")); m != nil {
				album, _ = strconv.Atoi(m[1])
			}
			if len(lib.byAlbum[album]) > 0 && lib.byAlbum[album][0].artist%4 != 0 {
				t := lib.byAlbum[album][0]
				releases = append(releases, map[string]any{"id": t.albumMBID(), "score": 100, "title": t.albumTitle(), "artist-credit": t.credit()})
				if album%3 == 0 {
					releases = append(releases, map[string]any{"id": historyMBID("edition", album), "score": 100, "title": t.albumTitle(), "artist-credit": t.credit()})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"count": len(releases), "releases": releases})
			return
		}
		recordings := []map[string]any{}
		// The artists that Navidrome cannot identify are unknown here as well.
		if m := historyRecordingQuery.FindStringSubmatch(r.URL.Query().Get("query")); m != nil && lib.byTitle[m[1]] != nil && lib.byTitle[m[1]].artist%4 != 0 {
			t := lib.byTitle[m[1]]
			recordings = append(recordings, map[string]any{"id": t.recordingMBID(), "score": 100, "length": 200000,
				"artist-credit": t.credit(), "releases": []map[string]any{{"title": t.albumTitle()}}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"count": len(recordings), "recordings": recordings})
		return
	}
	lib.count("musicbrainz " + parts[0] + " lookup")
	if lib.byMBID[parts[1]] != parts[0] {
		http.NotFound(w, r)
		return
	}
	body := map[string]any{"id": parts[1], "genres": []map[string]any{{"name": "rock", "count": 2}}, "first-release-date": "2001-05-01", "country": "GB"}
	if parts[0] == "release" {
		var tracks []map[string]any
		for _, t := range lib.tracks {
			if t.albumMBID() != parts[1] {
				continue
			}
			tracks = append(tracks, map[string]any{"title": t.title(), "length": 200000, "artist-credit": t.credit(), "recording": map[string]any{
				"id": t.recordingMBID(), "title": t.title(), "length": 200000, "artist-credit": t.credit(),
				"genres": []map[string]any{{"name": "rock", "count": 2}}, "first-release-date": "2001-05-01"}})
		}
		body["date"], body["media"] = "2001-05-01", []map[string]any{{"tracks": tracks}}
	}
	_ = json.NewEncoder(w).Encode(body)
}

// run drains the history of the seeded profile with the production providers and worker step.
func (lib *historyLibrary) run(t *testing.T, s *Sqlite) {
	t.Helper()
	navidrome := httptest.NewServer(http.HandlerFunc(lib.navidrome))
	t.Cleanup(navidrome.Close)
	musicBrainz := httptest.NewServer(http.HandlerFunc(lib.musicBrainz))
	t.Cleanup(musicBrainz.Close)
	subsonic, err := enrichment.NewSubsonic(navidrome.URL, "u=fixture&t=token&s=salt", "test", 5*time.Second, time.Nanosecond)
	require.NoError(t, err)
	registry := enrichment.NewRegistry()
	require.NoError(t, registry.Register(enrichment.SubsonicDescriptor, subsonic))
	require.NoError(t, registry.Register(enrichment.MusicBrainzDescriptor, newMusicBrainzProvider(t, musicBrainz.URL, "test", chainMusicBrainzBudget{client: musicBrainz.Client()})))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), registry))
	for {
		found, err := s.StepHistoricalEnrichment(t.Context(), registry)
		require.NoError(t, err)
		if !found {
			break
		}
		lib.steps++
	}
	require.Equal(t, scalar(t, s, `SELECT count(DISTINCT track_id) FROM listens`), scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE state IN ('found','absent')`), "every listened track must finish")
}

// TestHistoricalEnrichmentRequests prints the requests that a historical pass sends to each
// provider. The default size is the development database described in #85; the wall time of the
// test says nothing, because the servers are local and the providers are not paced.
func TestHistoricalEnrichmentRequests(t *testing.T) {
	if os.Getenv("TUNETRAIL_TEST_HISTORY_REQUESTS") != "1" {
		t.Skip("set TUNETRAIL_TEST_HISTORY_REQUESTS=1 to count the requests of a historical pass")
	}
	size := func(name string, fallback int) int {
		if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
			return n
		}
		return fallback
	}
	tracks, albums := size("TUNETRAIL_TEST_HISTORY_TRACKS", 12243), size("TUNETRAIL_TEST_HISTORY_ALBUMS", 1290)
	s := convertedOccurrenceFixture(t)
	// Only requests are counted, so the pass does not wait for the disk on every commit.
	execSQL(t, s, `PRAGMA synchronous=OFF`)
	lib := newHistoryLibrary(tracks, albums)
	lib.seed(t, s, tracks*44097/12243)
	started := time.Now()
	lib.run(t, s)
	names := make([]string, 0, len(lib.requests))
	for name := range lib.requests {
		names = append(names, name)
	}
	// The names sort by provider and then by endpoint.
	slices.Sort(names)
	totals := map[string]int{}
	for _, name := range names {
		totals[strings.Fields(name)[0]] += lib.requests[name]
		t.Logf("%-28s %6d", name, lib.requests[name])
	}
	t.Logf("%d tracks, %d albums, %d listens, %d steps, wall %s", len(lib.tracks), albums, scalar(t, s, `SELECT count(*) FROM listens`), lib.steps, time.Since(started).Round(time.Second))
	for provider, total := range totals {
		t.Logf("%-12s %6d requests, %s at 1 request per second", provider, total, (time.Duration(total) * time.Second).Round(time.Minute))
	}
}

// TestHistoricalEnrichmentRequestsPerAlbum is the small, always-run form of the count above: a
// historical pass asks Navidrome for each album once, whatever the number of its tracks (#85).
func TestHistoricalEnrichmentRequestsPerAlbum(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	lib := newHistoryLibrary(60, 8)
	lib.seed(t, s, 90)
	lib.run(t, s)
	albums, artists := map[int]bool{}, map[int]bool{}
	inLibrary := 0
	for _, track := range lib.tracks {
		if track.inLibrary {
			albums[track.album], artists[track.artist] = true, true
			inLibrary++
		}
	}
	require.Equal(t, 60, lib.requests["navidrome search3"])
	require.Equal(t, inLibrary, lib.requests["navidrome getSong"])
	require.Equal(t, len(albums), lib.requests["navidrome getAlbum"])
	require.LessOrEqual(t, lib.requests["navidrome getArtist"], len(artists))
	// MusicBrainz is asked for an album with its tracks at most once, and no longer for each recording.
	require.LessOrEqual(t, lib.requests["musicbrainz release lookup"], 8)
	require.LessOrEqual(t, lib.requests["musicbrainz release search"], 8)
	require.Less(t, lib.requests["musicbrainz recording lookup"], 20)
	// Only the tracks of the albums that MusicBrainz could not single out are searched one by one.
	require.Less(t, lib.requests["musicbrainz recording search"], 20)
	require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM releases WHERE musicbrainz_id IS NOT NULL`))
}

// TestHistoricalAlbumGivesItsTracksTheirRecordings follows one imported album that only MusicBrainz
// knows (#85): one search and one album answer for all its tracks, the IDs are declared for the
// profile, a later import of another track starts from the stored album, and a restart with
// nothing new asks nothing.
func TestHistoricalAlbumGivesItsTracksTheirRecordings(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	lib := newHistoryLibrary(3, 1)
	for i := range lib.tracks {
		lib.tracks[i].inLibrary = false
	}
	lib.seed(t, s, 2)
	albums := scalar(t, s, `SELECT count(*) FROM releases`)
	lib.run(t, s)
	require.Equal(t, 1, lib.requests["musicbrainz release search"])
	require.Equal(t, 1, lib.requests["musicbrainz release lookup"])
	require.Zero(t, lib.requests["musicbrainz recording search"])
	require.Zero(t, lib.requests["musicbrainz recording lookup"])
	declared := `SELECT count(*) FROM metadata_values WHERE profile_id=1 AND kind='mbid' AND source='` + enrichment.MusicBrainzDescriptor.Source + `'`
	for _, track := range lib.tracks[:2] {
		require.Equal(t, 1, scalar(t, s, declared+` AND occurrence_id=? AND value=?`, track.id, track.recordingMBID()))
	}
	require.Equal(t, 1, scalar(t, s, declared+` AND release_id IS NOT NULL AND value=?`, lib.tracks[0].albumMBID()))
	require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM releases WHERE musicbrainz_id IS NOT NULL`))
	require.Equal(t, 0, scalar(t, s, `SELECT count(*) FROM recordings WHERE musicbrainz_id IS NOT NULL`))
	require.Equal(t, albums, scalar(t, s, `SELECT count(*) FROM releases`), "no album is created or merged")
	// The album also answered for the recordings: their data arrived without a request of their own.
	require.Equal(t, 2, scalar(t, s, `SELECT count(DISTINCT occurrence_id) FROM descriptive_metadata WHERE profile_id=1 AND kind='first_recording_date'`))

	// A later import brings the third track. The providers and the cursors are new, as after a restart.
	restart := func() {
		s.historyProfile, s.historyOccurrence, s.historyAlbum, s.historyScanAfter = 0, 0, historyAlbum{}, time.Time{}
	}
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES(1,?,1700009000,'lastfm_import')`, lib.tracks[2].id)
	restart()
	lib.run(t, s)
	require.Equal(t, 1, lib.requests["musicbrainz release search"], "the stored album is not searched again")
	require.Equal(t, 2, lib.requests["musicbrainz release lookup"])
	require.Zero(t, lib.requests["musicbrainz recording search"])
	require.Equal(t, 1, scalar(t, s, declared+` AND occurrence_id=? AND value=?`, lib.tracks[2].id, lib.tracks[2].recordingMBID()))
	require.Equal(t, 1, scalar(t, s, declared+` AND release_id IS NOT NULL`))

	// An interrupted pass that comes back finds every album finished.
	restart()
	asked := lib.total
	lib.run(t, s)
	require.Equal(t, asked, lib.total)
}

// historyOrder drains the history with a fixed source and returns the profile and album of each
// lookup, in the order they ran.
func historyOrder(t *testing.T, s *Sqlite, restartAfter int) []string {
	t.Helper()
	var order []string
	r := historyRegistry(t, s, func(_ context.Context, req enrichment.Request) enrichment.Result {
		order = append(order, fmt.Sprintf("%d/%s", req.ProfileID, req.Snapshot.Release))
		return enrichment.Result{Status: enrichment.Absent}
	})
	for {
		if len(order) == restartAfter {
			// A restart loses the cursors, never the jobs.
			s.historyProfile, s.historyOccurrence, s.historyAlbum = 0, 0, historyAlbum{}
			restartAfter = -1
		}
		found, err := s.StepHistoricalEnrichment(t.Context(), r)
		require.NoError(t, err)
		if !found {
			return order
		}
	}
}

// TestHistoricalAdmissionFollowsAlbums checks the order of a historical pass (#85): the tracks of
// an album run together although their IDs are scattered, each profile has its own pass, a track
// without an album is not left behind, and an interrupted pass repeats nothing.
func TestHistoricalAdmissionFollowsAlbums(t *testing.T) {
	for _, restartAfter := range []int{-1, 7} {
		t.Run(fmt.Sprintf("restart after %d", restartAfter), func(t *testing.T) {
			s := convertedOccurrenceFixture(t)
			lib := newHistoryLibrary(40, 5)
			lib.seed(t, s, 40)
			execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,origin) SELECT 2,track_id,listened_at,'lastfm_import' FROM listens WHERE track_id%3=0;
 INSERT INTO recordings(id) VALUES(9000);
 INSERT INTO occurrences(id,recording_id,presented_title) VALUES(9000,9000,'Loose track');
 INSERT INTO occurrence_credits(occurrence_id,position,name) VALUES(9000,0,'Somebody');
 INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES(1,9000,1,'lastfm_import')`)
			order := historyOrder(t, s, restartAfter)
			require.Equal(t, scalar(t, s, `SELECT count(*) FROM (SELECT DISTINCT profile_id,track_id FROM listens)`), len(order), "one lookup per profile and track")
			require.Equal(t, len(order), scalar(t, s, `SELECT count(*) FROM enrichment_jobs WHERE state='absent'`))
			require.Contains(t, order, "1/")
			runs, groups := 0, map[string]bool{}
			for i, group := range order {
				groups[group] = true
				if i == 0 || order[i-1] != group {
					runs++
				}
			}
			if restartAfter < 0 {
				require.Equal(t, len(groups), runs, "every album of a profile runs in one piece: %v", order)
			} else {
				// The album cut by the restart may finish later, in a second piece.
				require.LessOrEqual(t, runs, len(groups)+1, "%v", order)
			}
		})
	}
}

// TestHistoricalAlbumKeepsLiveListensFirst shows that the album being admitted does not hold a new
// listen back: the live worker takes it while the history job is still waiting (#85).
func TestHistoricalAlbumKeepsLiveListensFirst(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	lib := newHistoryLibrary(12, 1)
	lib.seed(t, s, 12)
	var asked []string
	r := historyRegistry(t, s, func(_ context.Context, req enrichment.Request) enrichment.Result {
		asked = append(asked, req.Snapshot.Title)
		return enrichment.Result{Status: enrichment.Absent}
	})
	found, err := s.StepHistoricalEnrichment(t.Context(), r)
	require.NoError(t, err)
	require.True(t, found)
	queued, err := s.QueueHistoricalEnrichment(t.Context())
	require.NoError(t, err)
	require.True(t, queued)
	receipt := chainReceipt(t, s, "Live now", 1900000000)
	found, err = s.ResolveNextEnrichmentChain(t.Context(), r)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, "Live now", asked[len(asked)-1])
	require.Equal(t, "absent", jobState(t, s, receipt))
	require.Equal(t, 1, scalar(t, s, `SELECT count(*) FROM enrichment_jobs j JOIN ingest_events e USING(receipt_id) WHERE j.state='pending' AND e.source_type='enrichment-history'`))
}

// TestHistoricalAlbumSkipsIneligibleProfileOnce covers a profile that cannot be enriched: its
// albums are not walked again and again, and the pass still reaches the next profile (#85).
func TestHistoricalAlbumSkipsIneligibleProfileOnce(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	lib := newHistoryLibrary(24, 2)
	lib.seed(t, s, 24)
	execSQL(t, s, `INSERT INTO listens(profile_id,track_id,listened_at,origin) SELECT 2,track_id,listened_at,'lastfm_import' FROM listens WHERE track_id%2=0`)
	relayOnly := enrichment.Descriptor{ID: "relay-fixture", Source: "relay-fixture", Chains: []enrichment.Chain{enrichment.ChainIdentity}, Priority: 100, Eligibility: enrichment.EligibleProfileRelay}
	r := enrichment.NewRegistry()
	require.NoError(t, r.Register(relayOnly, chainProvider{"fixture", func(context.Context, enrichment.Request) enrichment.Result {
		return enrichment.Result{Status: enrichment.Absent}
	}}))
	require.NoError(t, s.ConfigureEnrichmentProviders(t.Context(), r))
	approveListenBrainz175(t, s, 2, enrichment.ListenBrainzBase, "token")
	visits := 0
	for {
		found, err := s.QueueHistoricalEnrichment(t.Context())
		require.NoError(t, err)
		if !found {
			break
		}
		visits++
	}
	second := scalar(t, s, `SELECT count(DISTINCT track_id) FROM listens WHERE profile_id=2`)
	require.Equal(t, second, scalar(t, s, `SELECT count(*) FROM enrichment_jobs`))
	require.Zero(t, scalar(t, s, `SELECT count(*) FROM ingest_events WHERE source_type='enrichment-history' AND profile_id=1`))
	// Each track of the first profile is seen at most twice: once in its album and once by the scan.
	require.LessOrEqual(t, visits, 2*24+second)
}

// TestHistoricalSnapshotKeepsTheCreditOrder checks the artist names of a historical lookup (#85):
// they come in the order of the credits, the main artist first, and no name comes twice. The
// album search relies on the first name being the main artist, not the first in the alphabet.
func TestHistoricalSnapshotKeepsTheCreditOrder(t *testing.T) {
	s := convertedOccurrenceFixture(t)
	execSQL(t, s, `INSERT INTO recordings(id) VALUES(9000);
 INSERT INTO occurrences(id,recording_id,presented_title) VALUES(9000,9000,'Credited track');
 INSERT INTO occurrence_credits(occurrence_id,position,name) VALUES(9000,0,'Zed'),(9000,1,'Abe'),(9000,2,'Zed');
 INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES(1,9000,1,'lastfm_import');
 INSERT INTO artists(id) VALUES(9101),(9102);
 INSERT INTO artist_aliases VALUES(9101,'Abe','fixture',1),(9102,'Zed','fixture',1),(9102,'Zed again','fixture',0);
 INSERT INTO releases(id) VALUES(9100);
 INSERT INTO tracks(id,release_id,duration) VALUES(9001,9100,200);
 INSERT INTO track_aliases VALUES(9001,'Catalog track','fixture',1);
 INSERT INTO artist_tracks VALUES(9101,9001,0),(9102,9001,1);
 INSERT INTO listens(profile_id,track_id,listened_at,origin) VALUES(1,9001,2,'lastfm_import')`)
	names := map[string][]string{}
	r := historyRegistry(t, s, func(_ context.Context, req enrichment.Request) enrichment.Result {
		names[req.Snapshot.Title] = req.Snapshot.ArtistNames
		return enrichment.Result{Status: enrichment.Absent}
	})
	for {
		found, err := s.StepHistoricalEnrichment(t.Context(), r)
		require.NoError(t, err)
		if !found {
			break
		}
	}
	require.Equal(t, []string{"Zed", "Abe"}, names["Credited track"], "the order of the credits")
	require.Equal(t, []string{"Zed", "Abe"}, names["Catalog track"], "the main artist of the catalog first")
}
