package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/testfixtures"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"

	migrations "github.com/ebrgr/tunetrail/db/migrations_sqlite"
)

// rediscoveryMeasureDB builds a temporary file database with the production DSN and opens it as the
// server does, so that the change observer and the rediscovery cache are the real ones.
// ISSUE301_DIR keeps the files after the run; by default they live in the test's temporary folder.
func rediscoveryMeasureDB(t *testing.T, name string, load func(*Sqlite)) (*Sqlite, string) {
	t.Helper()
	dir := os.Getenv("ISSUE301_DIR")
	if dir == "" {
		dir = t.TempDir()
	}
	require.NoError(t, os.MkdirAll(dir, 0o700))
	filename := filepath.Join(dir, name)
	_, err := os.Stat(filename)
	require.ErrorIs(t, err, os.ErrNotExist, "refusing to reuse %s", filename)
	dsn := sqliteURI(filename) + "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)"
	conn, err := sql.Open("sqlite", dsn)
	require.NoError(t, err)
	// One connection while loading: the temporary table of the generator belongs to it.
	conn.SetMaxOpenConns(1)
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations.Files)
	require.NoError(t, err)
	_, err = provider.Up(context.Background())
	require.NoError(t, err)
	load(&Sqlite{db: conn})
	conn.SetMaxOpenConns(0)
	s, err := newStatsStore(conn, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { s.Close(context.Background()) })
	return s, dsn
}

// TestIssue301RediscoveryMeasure times, on the production driver, the background scan of ISSUE-301
// and what the Home request pays for the list, over synthetic 100k/1M/3M listens in temporary file
// databases. It is opt-in (ISSUE301_MEASURE=1) and never touches a real database.
func TestIssue301RediscoveryMeasure(t *testing.T) {
	if os.Getenv("ISSUE301_MEASURE") != "1" {
		t.Skip("set ISSUE301_MEASURE=1 to run the ISSUE-301 measurements")
	}
	ctx := db.WithProfile(t.Context(), 1)
	now := time.Now().UTC().Truncate(time.Second)
	cutoff := db.RediscoveryCutoff(now)
	var report strings.Builder
	report.WriteString("# ISSUE-301 — medição refeita (bancos temporários)\n\n" +
		"Substitui `medicoes.md`, que é inválida: o gerador reavaliava `random()` numa CTE achatada, então a faixa " +
		"que decidia a data não era a faixa gravada (por isso 4 candidatos em 3 milhões).\n\n")
	fmt.Fprintf(&report, "Ambiente: %s/%s · driver modernc.org/sqlite · %s\n\n", runtime.GOOS, runtime.GOARCH, now.Format(time.RFC3339))
	report.WriteString("20 mil ocorrências em 10 mil gravações (duas edições cada); perfil consultado com 80% das escutas; " +
		"10% do total concentrado em 20 gravações antigas, para o pior caso da revalidação. " +
		"`GetRediscovery` é o custo completo que o request paga (versão, revalidação e dados de exibição dos cinco itens).\n\n")
	ms := func(d time.Duration) time.Duration { return d.Round(10 * time.Microsecond) }
	for _, total := range []int{100_000, 1_000_000, 3_000_000} {
		s, dsn := rediscoveryMeasureDB(t, fmt.Sprintf("listens-%d.db", total), func(s *Sqlite) {
			testfixtures.Profile(t, s, 1, "perf", "Perf", 1)
			testfixtures.Profile(t, s, 2, "other", "Other", 0)
			execSQL(t, s, `INSERT INTO releases(id,various_artists) VALUES(1,0)`)
			execSQL(t, s, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<20000)
				INSERT INTO tracks(id,release_id,duration) SELECT i,1,180 FROM n`)
			execSQL(t, s, `UPDATE occurrences SET recording_id=(SELECT recording_id FROM occurrences o WHERE o.id=(occurrences.id+1)/2*2-1) WHERE id%2=0`)
			// The track is stored first, so the date rule below reads the same value that is inserted.
			execSQL(t, s, `CREATE TEMP TABLE picked(i INTEGER PRIMARY KEY, track INTEGER NOT NULL)`)
			execSQL(t, s, fmt.Sprintf(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<%d)
				INSERT INTO picked SELECT i, CASE WHEN i%%10=0 THEN 1+(i/10)%%40 ELSE 1+abs(random())%%20000 END FROM n`, total))
			// Occurrences up to 5000 were last heard over a year ago, so they are all eligible.
			year := int64(365 * 86400)
			execSQL(t, s, fmt.Sprintf(`INSERT INTO listens(profile_id,track_id,listened_at,origin,event_id)
				SELECT CASE WHEN i%%5=1 THEN 2 ELSE 1 END, track,
				 CASE WHEN track<=5000 THEN %d-%d-abs(random())%%(9*%d) ELSE %d-abs(random())%%(10*%d) END,
				 'legacy', 'e'||i FROM picked`, now.Unix(), year, year, now.Unix(), year))
			execSQL(t, s, `ANALYZE`)
			require.Equal(t, total, scalar(t, s, `SELECT count(*) FROM listens`))
			require.Zero(t, scalar(t, s, `SELECT count(*) FROM listens WHERE track_id<=5000 AND listened_at>=?`, cutoff.Unix()),
				"generator: an occurrence meant to be forgotten was heard recently")
		})
		t.Logf("loaded %d", total)
		fmt.Fprintf(&report, "## %d escutas\n\n", total)

		var candidates []int32
		scan := func() time.Duration {
			begin := time.Now()
			var err error
			candidates, err = s.scanRediscovery(ctx, cutoff, now)
			require.NoError(t, err)
			return time.Since(begin)
		}
		requireCandidates := func() {
			require.Len(t, candidates, rediscoveryPool)
			for _, id := range candidates {
				require.LessOrEqual(t, id, int32(40), "a concentrated recording was expected")
			}
		}
		scan()
		requireCandidates()
		background := sample(t, scan, 5)

		var list db.Rediscovery
		get := func() time.Duration {
			begin := time.Now()
			var err error
			list, err = s.GetRediscovery(ctx, cutoff, now)
			require.NoError(t, err)
			return time.Since(begin)
		}
		first := get()
		firstPending := list.Pending
		require.Eventually(t, func() bool { get(); return !list.Pending }, rediscoveryTimeout, 20*time.Millisecond)
		require.Len(t, list.Items, rediscoveryShown)
		get()
		warm := sample(t, get, 100)
		uncached := func() time.Duration {
			s.rediscovery.mu.Lock()
			s.rediscovery.entries[1].checkedValid = false
			s.rediscovery.mu.Unlock()
			return get()
		}
		revalidation := sample(t, uncached, 30)

		// Concurrent ingestion through a second pool, as the production writer would. Every commit
		// changes data_version, so the request pays the full revalidation.
		writer, err := sql.Open("sqlite", dsn)
		require.NoError(t, err)
		stop, ingestDone := make(chan struct{}), make(chan []time.Duration)
		go func() {
			var commits []time.Duration
			for i := 0; ; i++ {
				select {
				case <-stop:
					ingestDone <- commits
					return
				default:
				}
				begin := time.Now()
				if _, err := writer.Exec(`INSERT INTO listens(profile_id,track_id,listened_at,origin,event_id) VALUES(1,?,?,'legacy',?)`,
					10001+i%10000, now.Unix()-int64(i/10000), fmt.Sprintf("w%d", i)); err != nil {
					t.Error(err)
					ingestDone <- commits
					return
				}
				commits = append(commits, time.Since(begin))
				// About 200 commits a second, far above real scrobbling. An unthrottled loop keeps
				// the WAL from ever checkpointing and fills the disk.
				time.Sleep(5 * time.Millisecond)
			}
		}()
		loadScan := sample(t, scan, 5)
		// The pause lets at least one commit land between two requests.
		loadGet := sample(t, func() time.Duration { time.Sleep(10 * time.Millisecond); return get() }, 100)
		close(stop)
		commits := <-ingestDone
		writer.Close()
		require.Len(t, list.Items, rediscoveryShown)
		var slowest time.Duration
		for _, c := range commits {
			slowest = max(slowest, c)
		}

		query, args := rediscoveryCheckQuery(1, candidates, cutoff)
		fmt.Fprintf(&report, "- cálculo de fundo (%d candidatos): mediana %s · máxima %s\n", len(candidates), ms(background.median), ms(background.max))
		fmt.Fprintf(&report, "- primeira visita: %s (lista pendente: %t)\n", ms(first), firstPending)
		fmt.Fprintf(&report, "- GetRediscovery sem escrita nova: mediana %s · p95 %s · máxima %s\n", ms(warm.median), ms(warm.p95), ms(warm.max))
		fmt.Fprintf(&report, "- GetRediscovery com revalidação completa: mediana %s · p95 %s · máxima %s\n", ms(revalidation.median), ms(revalidation.p95), ms(revalidation.max))
		fmt.Fprintf(&report, "- sob ingestão concorrente: cálculo mediana %s · GetRediscovery mediana %s, p95 %s, máxima %s · %d commits, o mais lento %s\n",
			ms(loadScan.median), ms(loadGet.median), ms(loadGet.p95), ms(loadGet.max), len(commits), ms(slowest))
		fmt.Fprintf(&report, "- plano do cálculo: `%s`\n", planOf(t, s, scopedRead(db.ProfileID(ctx), rediscoveryScanQuery), db.ProfileID(ctx), db.DatedListenStart, now.Unix(), cutoff.Unix(), rediscoveryPool))
		fmt.Fprintf(&report, "- plano da revalidação: `%s`\n\n", planOf(t, s, query, args...))
		// Written after each scale so a long 3M run cannot lose the smaller results.
		if out := os.Getenv("ISSUE301_REPORT"); out != "" {
			require.NoError(t, os.WriteFile(out, []byte(report.String()), 0o644))
		}
	}
	t.Log("\n" + report.String())
}
