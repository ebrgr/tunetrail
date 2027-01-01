package engine

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/imagepipeline"
	"github.com/stretchr/testify/require"
)

// TestArtworkRemoteLimit036 confirms oversized remote responses map to 413.
func TestArtworkRemoteLimit036(t *testing.T) {
	a := newProfileTestApp(t)
	ctx := context.Background()
	user, err := sessionUser160(a)
	require.NoError(t, err)
	require.NoError(t, a.store.Exec(`INSERT INTO artists(id) VALUES(10)`))
	require.NoError(t, a.store.Exec(`INSERT INTO artist_aliases VALUES(10,'Fake Artist','User',1)`))
	transport := artworkTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(io.LimitReader(strings.NewReader(strings.Repeat("x", imagepipeline.MaxBytes+1)), imagepipeline.MaxBytes+1))}, nil
	})
	_, err = admin.ReplaceArtwork(ctx, a.store, TestImageCache(), user, "artist", 10, "http://localhost/test", nil, admin.ArtworkClient{Transport: transport})
	require.ErrorIs(t, err, imagepipeline.ErrTooLarge)
}
