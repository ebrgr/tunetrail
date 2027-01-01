//go:build unix

package sqlite

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/ingest"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
)

// benchReconciliationItem names listen i of a fictional history over a catalog of tracks songs,
// ten per album and three albums per artist.
func benchReconciliationItem(i, tracks int) ingest.Item {
	t := i * 7919 % tracks
	return ingest.Item{Ordinal: i, ListenedAt: time.Unix(1500000000+int64(i)*240, 0), Snapshot: ingest.Snapshot{
		Artist: fmt.Sprintf("Fictional Artist %d", t/30), Title: fmt.Sprintf("Fictional Song %d", t), Release: fmt.Sprintf("Fictional Album %d", t/10)}}
}

// benchReconciliationStore writes a history of n listens on disk. In every 20 entries, 15 are stored,
// half of them with a receipt, and the returned items mix the decisions a real preview takes.
// The "first" history has an empty catalog, so every entry is new. The "no-album" one is the mixed
// history without album names, which takes other queries.
func benchReconciliationStore(b *testing.B, n int, history string) (*Sqlite, []ingest.Item) {
	b.Helper()
	tracks := max(n/5, 30)
	items := make([]ingest.Item, n)
	for i := range items {
		items[i] = benchReconciliationItem(i, tracks)
		if history == "no-album" {
			items[i].Snapshot.Release = ""
		}
	}
	// TUNETRAIL_BENCH_DIR keeps the prepared databases, so that a later process measures
	// its peak memory without preparing them.
	dir := b.TempDir()
	if kept := os.Getenv("TUNETRAIL_BENCH_DIR"); kept != "" {
		dir = filepath.Join(kept, fmt.Sprintf("%s-%d", history, n))
		if err := os.MkdirAll(dir, 0o700); err != nil {
			b.Fatal(err)
		}
	}
	s, err := New(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.Close(context.Background()) })
	seeded, err := s.Count(`SELECT count(*) FROM listening_profiles`)
	if err != nil {
		b.Fatal(err)
	}
	if seeded == 0 {
		testfixtures.Profile(b, s, 1, "one", "One", 0)
		if history != "first" {
			seedBenchReconciliation(b, s, items, tracks)
		}
	}
	if history == "first" {
		return s, items
	}
	for i := range items {
		switch snapshot := &items[i].Snapshot; i % 20 {
		case 14: // one second away from the stored listen
			items[i].ListenedAt = items[i].ListenedAt.Add(time.Second)
		case 17: // a known song written in another letter case
			snapshot.Title = fmt.Sprintf("FICTIONAL SONG %d", i*7919%tracks)
		case 18: // a new song of a known album
			snapshot.Title = fmt.Sprintf("Unheard song %d", i)
		case 19: // nothing is known
			snapshot.Artist, snapshot.Title = fmt.Sprintf("Unheard artist %d", i), fmt.Sprintf("Unheard song %d", i)
			if snapshot.Release != "" {
				snapshot.Release = fmt.Sprintf("Unheard album %d", i)
			}
		}
	}
	return s, items
}

// seedBenchReconciliation stores the catalog and the listens in one transaction.
func seedBenchReconciliation(b *testing.B, s *Sqlite, items []ingest.Item, tracks int) {
	b.Helper()
	tx, err := s.db.BeginTx(b.Context(), nil)
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(query string, args ...any) {
		if _, err := tx.Exec(query, args...); err != nil {
			b.Fatal(err)
		}
	}
	const seq = `WITH RECURSIVE seq(n) AS (SELECT 0 UNION ALL SELECT n+1 FROM seq WHERE n<?-1) `
	artists, releases := (tracks+29)/30, (tracks+9)/10
	exec(`INSERT INTO artists(id) `+seq+`SELECT n+1 FROM seq`, artists)
	exec(`INSERT INTO artist_aliases `+seq+`SELECT n+1,'Fictional Artist '||n,'Canonical',1 FROM seq`, artists)
	if items[0].Snapshot.Release == "" {
		exec(`INSERT INTO recordings(id) `+seq+`SELECT n+1 FROM seq`, tracks)
		exec(`INSERT INTO occurrences(id,recording_id,presented_title) `+seq+`SELECT n+1,n+1,'Fictional Song '||n FROM seq`, tracks)
		exec(`INSERT INTO occurrence_credits(occurrence_id,position,name,artist_id) `+seq+`SELECT n+1,0,'Fictional Artist '||(n/30),n/30+1 FROM seq`, tracks)
	} else {
		exec(`INSERT INTO releases(id) `+seq+`SELECT n+1 FROM seq`, releases)
		exec(`INSERT INTO release_aliases `+seq+`SELECT n+1,'Fictional Album '||n,'Canonical',1 FROM seq`, releases)
		exec(`INSERT INTO artist_releases `+seq+`SELECT n/3+1,n+1,1 FROM seq`, releases)
		exec(`INSERT INTO tracks(id,release_id,duration) `+seq+`SELECT n+1,n/10+1,180 FROM seq`, tracks)
		exec(`INSERT INTO track_aliases `+seq+`SELECT n+1,'Fictional Song '||n,'Canonical',1 FROM seq`, tracks)
		exec(`INSERT INTO artist_tracks `+seq+`SELECT n/30+1,n+1,1 FROM seq`, tracks)
	}
	exec(`INSERT INTO integrations(id,profile_id,source_type,created_at) VALUES('bench',1,'listenbrainz',0)`)
	for i, item := range items {
		if i%20 > 14 {
			continue
		}
		track, at, event := i*7919%tracks+1, item.ListenedAt.Unix(), fmt.Sprintf("bench-%d", i)
		exec(`INSERT INTO listens(profile_id,track_id,listened_at,event_id,origin) VALUES(1,?,?,?,'listenbrainz_api')`, track, at, event)
		if i%2 == 1 {
			continue
		}
		raw, err := json.Marshal(item.Snapshot)
		if err != nil {
			b.Fatal(err)
		}
		exec(`INSERT INTO ingest_events(receipt_id,profile_id,source_instance_id,schema_version,source_type,adapter_version,batch_id,item_ordinal,
			operation,received_at,listened_at,time_precision,time_semantics,original_snapshot,snapshot_digest,digest_version,
			state,identity_status,duplicate_decision,event_id,occurrence_id,recording_id,resolution_version)
			SELECT ?1,1,'bench',1,'listenbrainz','1','bench',?2,'single',0,?3,'second','start',?4,'digest','1',
			'accepted','resolved','different',?1,o.id,o.recording_id,1 FROM occurrences o WHERE o.id=?5`, event, i, at, string(raw), track)
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
}

// BenchmarkReconciliationPreview measures the preview alone (#161). Besides the elapsed time it reports
// the CPU time, which other programs disturb less, and the highest memory use of the whole process,
// because SQLite allocates outside the Go heap. Example with one preview of each size:
//
//	go test ./internal/db/sqlite -run '^$' -bench ReconciliationPreview -benchtime 1x
func BenchmarkReconciliationPreview(b *testing.B) {
	for _, history := range []string{"first", "mixed", "no-album"} {
		for _, n := range []int{1000, 20000, 100000} {
			b.Run(fmt.Sprintf("%s/%d", history, n), func(b *testing.B) {
				s, items := benchReconciliationStore(b, n, history)
				// Requests can be cancelled, and the driver does extra work for such a context.
				ctx, cancel := context.WithCancel(b.Context())
				defer cancel()
				runtime.GC()
				var before, after syscall.Rusage
				counts := map[string]int{}
				if err := syscall.Getrusage(syscall.RUSAGE_SELF, &before); err != nil {
					b.Fatal(err)
				}
				for b.Loop() {
					decisions, err := s.PreviewReconciliation(ctx, 1, items)
					if err != nil {
						b.Fatal(err)
					}
					clear(counts)
					for _, d := range decisions {
						counts[d]++
					}
				}
				if err := syscall.Getrusage(syscall.RUSAGE_SELF, &after); err != nil {
					b.Fatal(err)
				}
				cpu := after.Utime.Nano() + after.Stime.Nano() - before.Utime.Nano() - before.Stime.Nano()
				b.ReportMetric(float64(cpu)/float64(b.N), "cpu-ns/op")
				maxRSS := int64(after.Maxrss)
				if runtime.GOOS != "darwin" {
					maxRSS *= 1024 // the other systems report KiB
				}
				b.ReportMetric(float64(maxRSS)/(1<<20), "peak-MiB")
				b.Logf("decisions: %v", counts)
			})
		}
	}
}
