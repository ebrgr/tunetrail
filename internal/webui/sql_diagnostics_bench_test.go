package webui

import (
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/engine/middleware"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/rs/zerolog"
)

// BenchmarkSQLDiagnosticsOff uses the same fictional data and log level on either revision.
func BenchmarkSQLDiagnosticsOff(b *testing.B) {
	old := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
	b.Cleanup(func() { zerolog.SetGlobalLevel(old) })
	store := pageStore(b)

	b.Run("CheapQuery", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			var value int
			if err := store.QueryRow("SELECT ?", 7).Scan(&value); err != nil || value != 7 {
				b.Fatalf("cheap query: value %d, error %v", value, err)
			}
		}
	})

	b.Run("AllTimeHome", func(b *testing.B) {
		now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
		if err := store.Exec("DELETE FROM listens"); err != nil {
			b.Fatal(err)
		}
		if err := store.Exec(`WITH RECURSIVE seq(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM seq WHERE n<12000)
			INSERT INTO listens(profile_id,track_id,listened_at,duration_played,event_id)
			SELECT 1,(n%2)+1,?-n*600,180,'bench-'||n FROM seq`, now.Unix()); err != nil {
			b.Fatal(err)
		}
		pages, err := NewHandler(store, Options{Now: func() time.Time { return now }})
		if err != nil {
			b.Fatal(err)
		}
		// Include the real access middleware and warm the same data before taking samples.
		handler := middleware.WithRequestID(middleware.Logger(logger.New(io.Discard, zerolog.TraceLevel))(pages))
		const path = "/alpha?period=all_time&tz=UTC"
		if response := pageRequest(handler, path); response.Code != http.StatusOK {
			b.Fatalf("all-time Home returned %d", response.Code)
		}
		b.ReportAllocs()
		for b.Loop() {
			if response := pageRequest(handler, path); response.Code != http.StatusOK {
				b.Fatalf("all-time Home returned %d", response.Code)
			}
		}
	})
}
