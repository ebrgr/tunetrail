package middleware

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/rs/zerolog"
)

// logLines parses every JSON log line written to buf.
func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(line, &m); err != nil {
			t.Fatalf("log line is not JSON: %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

// TestRequestLinesCarryMinimumFields proves the access line and handler lines
// carry type, component and the request_id of the request (ISSUE-112).
func TestRequestLinesCarryMinimumFields(t *testing.T) {
	var out bytes.Buffer
	base := logger.New(&out, zerolog.DebugLevel)
	mux := http.NewServeMux()
	mux.HandleFunc("/x", func(w http.ResponseWriter, r *http.Request) {
		logger.FromContext(r.Context()).Info().Msg("in-handler")
		w.WriteHeader(http.StatusNoContent)
	})
	handler := WithRequestID(Logger(base)(mux))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/x", nil)
	handler.ServeHTTP(rec, req)

	reqID := rec.Header().Get("X-Request-ID")
	if len(reqID) != 8 {
		t.Fatalf("request_id = %q, want 8 characters", reqID)
	}
	var access, app map[string]any
	for _, m := range logLines(t, &out) {
		if id, _ := m["request_id"].(string); id != reqID {
			t.Errorf("line does not carry the request_id %q: %v", reqID, m)
		}
		switch m["type"] {
		case "access":
			access = m
		case "app":
			app = m
		default:
			t.Errorf("unexpected type %v in line %v", m["type"], m)
		}
	}
	if access == nil || app == nil {
		t.Fatalf("expected one access and one app line, got %v", logLines(t, &out))
	}
	for name, m := range map[string]map[string]any{"access": access, "app": app} {
		if m["component"] != "engine/middleware" {
			t.Errorf("%s line component = %v, want engine/middleware", name, m["component"])
		}
	}
}

// TestRequestLoggerReachesBackgroundWork proves a goroutine started by a
// request keeps the request logger, so its lines carry the request_id.
func TestRequestLoggerReachesBackgroundWork(t *testing.T) {
	var out bytes.Buffer
	// The background goroutine and the access-line defer of the request both
	// write to out concurrently, so the writer must be synchronized (ISSUE-296).
	// Production writes to os.Stdout, which is safe, so this is test-only.
	base := logger.New(zerolog.SyncWriter(&out), zerolog.DebugLevel)
	done := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/x", func(w http.ResponseWriter, r *http.Request) {
		go func() {
			defer close(done)
			logger.FromContext(r.Context()).Info().Msg("background")
		}()
		w.WriteHeader(http.StatusNoContent)
	})
	handler := WithRequestID(Logger(base)(mux))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/x", nil)
	handler.ServeHTTP(rec, req)
	<-done

	reqID := rec.Header().Get("X-Request-ID")
	var background map[string]any
	for _, m := range logLines(t, &out) {
		if m["message"] == "background" {
			background = m
		}
	}
	if background == nil {
		t.Fatal("background line not found")
	}
	if background["request_id"] != reqID {
		t.Errorf("background line lost the request_id: got %v, want %q", background["request_id"], reqID)
	}
}

// TestWithProfileBindsProfileSlug proves profile resolution adds the slug to
// the request logger while keeping the request_id (ISSUE-112).
func TestWithProfileBindsProfileSlug(t *testing.T) {
	var out bytes.Buffer
	base := logger.New(&out, zerolog.DebugLevel)
	reqLogger := base.With().Str("request_id", "abcd1234").Logger()
	ctx := withProfile(logger.NewContext(&reqLogger), &models.ListeningProfile{ID: 7, Slug: "seven"})
	logger.FromContext(ctx).Info().Msg("scoped")

	got := logLines(t, &out)
	if len(got) != 1 {
		t.Fatalf("expected one line, got %v", got)
	}
	m := got[0]
	if m["profile"] != "seven" {
		t.Errorf("profile = %v, want seven", m["profile"])
	}
	if m["request_id"] != "abcd1234" {
		t.Errorf("request_id = %v, want abcd1234", m["request_id"])
	}
}
