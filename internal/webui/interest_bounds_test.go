package webui

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
)

// TestInterestCurveStaysWithinEachInterval detects overshoot below zero and above peaks.
func TestInterestCurveStaysWithinEachInterval(t *testing.T) {
	for _, counts := range [][]int64{{0, 0, 4, 0, 0}, {0, 10, 0, 10, 0}, {1, 2, 3, 4}, {7, 7, 7}, {9, 2, 0}, {1, 2, 8, 9, 20}, {20, 19, 5, 4, 0}} {
		t.Run(fmt.Sprint(counts), func(t *testing.T) {
			items := make([]db.InterestBucket, len(counts))
			var peak int64
			for i, count := range counts {
				items[i] = db.InterestBucket{BucketStart: time.Unix(int64(i), 0), BucketEnd: time.Unix(int64(i+1), 0), ListenCount: count}
				peak = max(peak, count)
			}
			graph, err := buildInterest(items, time.UTC, "interest")
			if err != nil {
				t.Fatal(err)
			}
			parts := strings.Split(graph.Line, " C")
			if len(parts) != len(counts) {
				t.Fatalf("unexpected segments: %q", graph.Line)
			}
			for i, segment := range parts[1:] {
				var x1, y1, x2, y2, x3, y3 float64
				if n, err := fmt.Sscanf(segment, "%f,%f %f,%f %f,%f", &x1, &y1, &x2, &y2, &x3, &y3); err != nil || n != 6 {
					t.Fatalf("invalid segment %q: %v", segment, err)
				}
				start := 108 - float64(counts[i])/float64(peak)*96
				end := 108 - float64(counts[i+1])/float64(peak)*96
				lo, hi := math.Min(start, end)-0.001, math.Max(start, end)+0.001
				for step := 0; step <= 100; step++ {
					u := float64(step) / 100
					v := 1 - u
					y := v*v*v*start + 3*v*v*u*y1 + 3*v*u*u*y2 + u*u*u*y3
					if y < lo || y > hi {
						t.Fatalf("segment %d exceeds [%f,%f]: %f", i, lo, hi, y)
					}
				}
			}
		})
	}
}

// TestInterestCurveTangents checks the join at every point: the same slope on both
// sides, the harmonic mean inside monotone runs and flat everywhere else (ISSUE-077).
func TestInterestCurveTangents(t *testing.T) {
	// Asymmetric monotone rise, a plateau, a peak, an asymmetric fall and a valley.
	counts := []int64{0, 1, 7, 9, 20, 20, 24, 12, 10, 0, 4}
	items := make([]db.InterestBucket, len(counts))
	for i, count := range counts {
		items[i] = db.InterestBucket{BucketStart: time.Unix(int64(i), 0), BucketEnd: time.Unix(int64(i+1), 0), ListenCount: count}
	}
	graph, err := buildInterest(items, time.UTC, "interest")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(graph.Line, " C")[1:]
	if len(parts) != len(counts)-1 {
		t.Fatalf("unexpected segments: %q", graph.Line)
	}
	// leaving[i] and arriving[i] are the control point offsets around point i.
	height := func(i int) float64 { return 108 - float64(counts[i])/24*96 }
	leaving, arriving := make([]float64, len(counts)), make([]float64, len(counts))
	for i, segment := range parts {
		var x1, y1, x2, y2, x3, y3 float64
		if n, err := fmt.Sscanf(segment, "%f,%f %f,%f %f,%f", &x1, &y1, &x2, &y2, &x3, &y3); err != nil || n != 6 {
			t.Fatalf("invalid segment %q: %v", segment, err)
		}
		leaving[i], arriving[i+1] = y1-height(i), height(i+1)-y2
	}
	for i := range counts {
		want := 0.0
		if i > 0 && i < len(counts)-1 {
			before, after := height(i)-height(i-1), height(i+1)-height(i)
			if before*after > 0 {
				want = 2 * before * after / (before + after) / 3
			}
		}
		// The first point has no arriving side and the last has no leaving side.
		if i < len(counts)-1 && math.Abs(leaving[i]-want) > 0.002 {
			t.Fatalf("point %d leaves with %f, want %f", i, leaving[i], want)
		}
		if i > 0 && math.Abs(arriving[i]-want) > 0.002 {
			t.Fatalf("point %d arrives with %f, want %f", i, arriving[i], want)
		}
	}
}
