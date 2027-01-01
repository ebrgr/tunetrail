package images

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/queue"
	"github.com/rs/zerolog"
)

// TestSubsonicRequestErrorRedactsCredentials checks that an invalid request cannot echo its query.
func TestSubsonicRequestErrorRedactsCredentials(t *testing.T) {
	const secret = "fixture-navidrome-password"
	var logs bytes.Buffer
	l := zerolog.New(&logs).Level(zerolog.DebugLevel)
	client := &SubsonicClient{url: "http://127.0.0.1:1"}
	var response SubsonicAlbumResponse
	err := client.getEntity(logger.NewContext(&l), "/rest/search3?u=user&p="+secret+"\n", &response)
	if err == nil || err.Error() != "Subsonic request could not be created" {
		t.Fatal("expected a sanitized Subsonic request error")
	}
	if bytes.Contains(logs.Bytes(), []byte(secret)) {
		t.Fatal("credential appeared in logs")
	}
}

// TestSubsonicAPIKeyStaysOutOfLogs covers a server that repeats the request credentials in its image
// address, a failed answer and a transport error (#97).
func TestSubsonicAPIKeyStaysOutOfLogs(t *testing.T) {
	const secret = "fictional-navidrome-key"
	mode := "echo"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != "/rest/search3":
			w.WriteHeader(http.StatusNotFound)
		case mode == "echo":
			_, _ = w.Write([]byte(`{"subsonic-response":{"status":"ok","searchResult3":{"artist":[{"name":"Artist","artistImageUrl":"http://` + r.Host + `/rest/getCoverArt?` + r.URL.RawQuery + `"}]}}}`))
		default:
			http.Error(w, r.URL.RawQuery, http.StatusBadGateway)
		}
	}))
	var logs bytes.Buffer
	l := zerolog.New(&logs).Level(zerolog.TraceLevel)
	client := &SubsonicClient{url: server.URL, authParams: "apiKey=" + secret, requestQueue: queue.NewRequestQueue(100, 100)}
	defer client.Shutdown()
	for _, mode = range []string{"echo", "failed", "unreachable"} {
		if mode == "unreachable" {
			server.Close()
		}
		_, err := client.GetArtistImage(logger.NewContext(&l), nil, "Artist")
		if err == nil || bytes.Contains([]byte(err.Error()), []byte(secret)) {
			t.Fatalf("%s: missing or unsafe error", mode)
		}
	}
	if logs.Len() == 0 || bytes.Contains(logs.Bytes(), []byte(secret)) {
		t.Fatal("no logs, or the API key appeared in them")
	}
}

// TestProviderFailureDoesNotLogCredentials checks HTTP and transport errors with a fictional key.
func TestProviderFailureDoesNotLogCredentials(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer server.Close()
	var logs bytes.Buffer
	l := zerolog.New(&logs).Level(zerolog.DebugLevel)
	ctx := logger.NewContext(&l)
	c := &LastFMClient{baseUrl: server.URL, apiKey: "fictional-api-secret", requestQueue: queue.NewRequestQueue(100, 100)}
	defer c.Shutdown()
	if _, err := c.getEntity(ctx, url.Values{"method": {"artist.getInfo"}}); err == nil || bytes.Contains([]byte(err.Error()), []byte(c.apiKey)) {
		t.Fatal("expected a sanitized upstream error")
	}
	// A closed local listener deterministically returns a transport error containing the URL internally.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := ln.Addr().String()
	_ = ln.Close()
	c.baseUrl = "http://" + address
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if _, err := c.getEntity(ctx, url.Values{"method": {"artist.getInfo"}}); err == nil || bytes.Contains([]byte(err.Error()), []byte(c.apiKey)) {
		t.Fatal("expected a sanitized transport error")
	}
	if bytes.Contains(logs.Bytes(), []byte("fictional-api-secret")) {
		t.Fatal("credential appeared in logs")
	}
}
