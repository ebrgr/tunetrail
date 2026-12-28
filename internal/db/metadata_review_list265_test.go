package db

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestMetadataReviewList265 covers user input and the legacy multiline representation.
func TestMetadataReviewList265(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		want        []string
	}{
		{"comma", "rock, mpb", []string{"rock", "mpb"}},
		{"semicolon", "rock;mpb", []string{"rock", "mpb"}},
		{"spaces", "  Rock ,  MPB ; Jazz  ", []string{"Rock", "MPB", "Jazz"}},
		{"empty", " , ; , ", nil},
		{"empty_between", "Rock,,; ;MPB,", []string{"Rock", "MPB"}},
		{"case_and_order", " MPB;Rock,mpb;JAZZ, ROCK;jazz", []string{"MPB", "Rock", "JAZZ"}},
		{"unicode", " Å ; å , MPB ", []string{"Å", "MPB"}},
		{"legacy_newlines", "Rock\r\nMPB\nrock", []string{"Rock", "MPB"}},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, tc.want, MetadataReviewList(tc.input)) })
	}
	require.Equal(t, MetadataReviewFingerprint("genre", "Rock, MPB"), MetadataReviewFingerprint("genre", " Rock ; MPB;rock ,,"))
	require.NotEqual(t, MetadataReviewFingerprint("genre", "Rock, MPB"), MetadataReviewFingerprint("genre", "MPB, Rock"), "reordering is an edit")
}
