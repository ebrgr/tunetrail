package engine

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"testing"

	"github.com/ebrgr/tunetrail/internal/export"
	"github.com/stretchr/testify/require"
)

// interestSection matches the time-dependent interest graph on entity pages.
var interestSection = regexp.MustCompile(`(?s)<section class="media-interest".*?</section>`)

// TestOccurrenceHTTPCompatibility183 compares retained reads and upstream snapshots across archive mutations.
func TestOccurrenceHTTPCompatibility183(t *testing.T) {
	a := newProfileTestApp(t)
	for _, statement := range []string{
		`INSERT INTO artists(id) VALUES(1);
		  INSERT INTO artist_aliases VALUES(1,'Artist','Canonical',1);
		  INSERT INTO releases(id) VALUES(1),(2);
		  INSERT INTO release_aliases VALUES(1,'Album','Canonical',1),(2,'Single','Canonical',1);
		  INSERT INTO artist_releases VALUES(1,1,1),(1,2,1);
		  INSERT INTO tracks(id,release_id,duration) VALUES(1,1,180),(2,2,180);
		  INSERT INTO artist_tracks VALUES(1,1,1),(1,2,1);
		  INSERT INTO track_aliases VALUES(1,'Intro','Canonical',1),(2,'Intro','Canonical',1)`,
		`INSERT INTO listens(profile_id,track_id,listened_at,event_id,client,duration_played)
		  VALUES(1,1,1700000000,'first','A',120),(2,1,1700000000,'other','B',0),(1,2,1700000000,'single','A',NULL)`,
	} {
		require.NoError(t, a.store.Exec(statement))
	}

	const prefix = "/apis/tunetrail/v1/profiles/"
	read := func(slug string) map[string]any {
		t.Helper()
		result := map[string]any{}
		paths := []string{"stats?period=all_time", "export?version=1", "export"}
		for i := range paths {
			paths[i] = prefix + slug + "/" + paths[i]
		}
		paths = append(paths, "/apis/listenbrainz/1/user/"+slug+"/listens?count=1", "/apis/listenbrainz/1/user/"+slug+"/listens?max_ts=1700000001")
		for _, group := range []string{"artists", "releases", "recordings"} {
			paths = append(paths, "/apis/listenbrainz/1/stats/user/"+slug+"/"+group+"?range=all_time")
		}
		for _, path := range paths {
			w := a.request("GET", path, "", "", true)
			require.Equal(t, 200, w.Code, path+": "+w.Body.String())
			var payload any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &payload))
			if object, ok := payload.(map[string]any); ok {
				delete(object, "exported_at")
				if upstream, ok := object["payload"].(map[string]any); ok {
					delete(upstream, "to_ts")
					delete(upstream, "last_updated")
				}
				if period, ok := object["range"].(map[string]any); ok {
					delete(period, "to")
				}
				// The archive's event order is a cursor detail, while v1 entries have no ID.
				if path == prefix+slug+"/export?version=1" {
					entries := object["listens"].([]any)
					sort.Slice(entries, func(i, j int) bool { return fmt.Sprint(entries[i]) < fmt.Sprint(entries[j]) })
				}
			}
			result[path] = payload
		}
		// Local catalog/search parity is now checked through the owning documents.
		for _, page := range []string{"search?q=Intro", "track/1", "album/1"} {
			path := "/" + slug + "/" + page
			w := a.request("GET", path, "", "", true)
			require.Equal(t, 200, w.Code, path)
			// The interest graph buckets end at the current time, so its whole section
			// differs between two reads; graph totals have their own tests.
			result[path] = interestSection.ReplaceAllString(w.Body.String(), "")
		}
		return result
	}

	before := read("default")
	other := read("second")

	require.Equal(t, before, read("default"))
	require.Equal(t, other, read("second"))

	backup := a.request("GET", prefix+"default/export", "", "", true)
	require.Equal(t, 200, backup.Code)
	var doc export.KoitoExport
	require.NoError(t, json.Unmarshal(backup.Body.Bytes(), &doc))
	require.Equal(t, export.ArchiveVersion, doc.Version)
	require.Len(t, doc.Listens, 2)
	require.NotNil(t, doc.Listens[0].DurationPlayed)
	require.EqualValues(t, 120, *doc.Listens[0].DurationPlayed)
	require.Nil(t, doc.Listens[1].DurationPlayed)
	legacy := a.request("GET", prefix+"default/export?version=1", "", "", true)
	var old export.KoitoExport
	require.NoError(t, json.Unmarshal(legacy.Body.Bytes(), &old))
	require.Equal(t, "1", old.Version)
	require.Len(t, old.Listens, 2)
	require.Nil(t, old.Listens[0].Identity)

	mergeForm332(t, a, "default", "track", 1, 2)
	require.Equal(t, 303, undoForm332(t, a, "default", 1, 2).Code)
	require.Equal(t, before, read("default"))
	require.Equal(t, other, read("second"))

	deleted := removeListen332(t, a, a.cookie, "default", 1, 1700000000, "first")
	require.Equal(t, 303, deleted.Code, deleted.Body.String())
	require.Equal(t, other, read("second"))
	for range 2 {
		upload := a.adminUpload(t, "POST", "/admin/profile/1/import", map[string]string{"format": "tunetrail"}, "file", "history.json", backup.Body.Bytes(), true)
		require.Equal(t, 303, upload.Code, upload.Body.String())
	}
	require.Equal(t, before, read("default"))
	require.Equal(t, other, read("second"))
}

// TestOccurrenceArchiveLocalNamespaceScope checks the owner upload and the trusted root path.
func TestOccurrenceArchiveLocalNamespaceScope(t *testing.T) {
	a := newProfileTestApp(t)
	cookie, owner := owner160(t, a)
	const otherTrack = 2
	require.NoError(t, a.store.Exec(fmt.Sprintf(`
		INSERT INTO artists(id) VALUES(1);
		INSERT INTO artist_aliases VALUES(1,'Artist','Canonical',1);
		INSERT INTO releases(id) VALUES(1);
		INSERT INTO release_aliases VALUES(1,'Album','Canonical',1);
		INSERT INTO tracks(id,release_id,duration) VALUES(1,1,120),(2,1,130);
		INSERT INTO track_aliases VALUES(1,'Owner track','Canonical',1),(2,'Other track','Canonical',1);
		INSERT INTO artist_tracks VALUES(1,1,1),(1,2,1);
		INSERT INTO listens(profile_id,track_id,listened_at,event_id) VALUES(%d,1,1700000000,'owner-original'),
			(2,2,1700000000,'other-original')`, owner.ID)))

	actor := &profileTestApp{store: a.store, router: a.router, cookie: cookie}
	prefix := "/apis/tunetrail/v1/profiles/" + owner.Slug
	otherPage := "/" + owner.Slug + "/track/2"
	require.Equal(t, 404, actor.request("GET", otherPage, "", "", true).Code)
	out := actor.request("GET", prefix+"/export", "", "", true)
	require.Equal(t, 200, out.Code, out.Body.String())
	var doc export.KoitoExport
	require.NoError(t, json.Unmarshal(out.Body.Bytes(), &doc))
	require.Len(t, doc.Listens, 1)
	original := doc.Listens[0].Identity
	require.NotEmpty(t, original.CatalogNamespace)
	importArchive := func(who *profileTestApp, target string, id int32, event string) {
		t.Helper()
		original.OccurrenceID, original.EventID = id, event
		data, err := json.Marshal(doc)
		require.NoError(t, err)
		p, err := a.store.GetListeningProfile(t.Context(), target)
		require.NoError(t, err)
		w := who.adminUpload(t, "POST", fmt.Sprintf("/admin/profile/%d/import", p.ID), map[string]string{"format": "tunetrail"}, "file", "history.json", data, true)
		require.Equal(t, 303, w.Code, w.Body.String())
	}
	importedTrack := func(profile int32, event string) int32 {
		t.Helper()
		var track int32
		require.NoError(t, a.store.QueryRow(`SELECT l.track_id FROM listens l JOIN archive_events e USING(profile_id,event_id)
			WHERE l.profile_id=? AND e.source_event_id=?`, profile, event).Scan(&track))
		return track
	}

	importArchive(actor, owner.Slug, 1, "owner-known")
	require.EqualValues(t, 1, importedTrack(owner.ID, "owner-known"))
	importArchive(actor, owner.Slug, otherTrack, "owner-edited")
	created := importedTrack(owner.ID, "owner-edited")
	require.Greater(t, created, int32(otherTrack))
	require.Equal(t, 404, actor.request("GET", otherPage, "", "", true).Code)
	require.Equal(t, 404, actor.request("GET", "/"+owner.Slug+"/track/2", "", "", true).Code)

	// The existing profile mapping remains valid even if its first listen is removed.
	require.Equal(t, 303, removeListen332(t, a, cookie, owner.Slug, int(created), 1700000000, "owner-edited").Code)
	importArchive(actor, owner.Slug, otherTrack, "owner-mapped")
	require.Equal(t, created, importedTrack(owner.ID, "owner-mapped"))
	require.Equal(t, 404, actor.request("GET", otherPage, "", "", true).Code)

	importArchive(a, "empty", otherTrack, "root-edited")
	require.EqualValues(t, otherTrack, importedTrack(3, "root-edited"))
}
