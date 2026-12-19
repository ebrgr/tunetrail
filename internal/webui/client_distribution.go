package webui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/ebrgr/tunetrail/internal/db"
)

// SoftwareSlice is one segment of the stacked bar and one legend row.
type SoftwareSlice struct {
	Label       string // user-declared client name, or empty for the aggregate rows
	Count       int64
	Percent     float32 // share of the dated period total, before the Top 5 cut
	X, Width    string  // formatted SVG offsets in the 0..100 viewBox
	Class       string  // sw-c0..sw-c4, sw-others or sw-none
	OthersNames int     // number of distinct names folded into the Others segment
	NotInformed bool
}

// SoftwareRow is one complete table row; the presentation keeps every distinct name.
type SoftwareRow struct {
	Label       string
	Count       int64
	Percent     float32
	NotInformed bool
}

// SoftwareDistribution is the declared-client breakdown of the selected period (ISSUE-302).
type SoftwareDistribution struct {
	Total        int64
	TotalPercent float32
	AllTime      bool
	Slices       []SoftwareSlice
	Table        []SoftwareRow
}

// canonicalClients maps known declared clients by Unicode simple-fold key (study 094, section 7).
// Protocol, origin and similarity never rename an unknown client.
var canonicalClients = map[string]string{
	"NAVIDROME":    "Navidrome",
	"NAVIBEAT":     "Navibeat",
	"SPOTIFY":      "Spotify",
	"LISTENBRAINZ": "ListenBrainz",
}

// normalizeClient trims and applies known canonical labels; unknown spellings remain
// available for frequency selection, and empty clients report notInformed.
func normalizeClient(raw string) (label string, notInformed bool) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", true
	}
	if canonical, ok := canonicalClients[clientCaseKey(name)]; ok {
		return canonical, false
	}
	return name, false
}

// clientCaseKey uses Unicode simple case folding, matching strings.EqualFold without
// collapsing accents, internal spaces, punctuation or version suffixes.
func clientCaseKey(name string) string {
	return strings.Map(func(r rune) rune {
		key := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			if next < key {
				key = next
			}
		}
		return key
	}, name)
}

type clientEntry struct {
	label string
	count int64
}

// buildSoftwareDistribution merges case-equivalent names, selects the most-played
// spelling and keeps the Top 5 plus Others and not-informed, with every group in the table.
func buildSoftwareDistribution(rows []db.ClientCount) SoftwareDistribution {
	dist := SoftwareDistribution{}
	merged := map[string]map[string]int64{}
	var notInformed int64
	for _, row := range rows {
		label, empty := normalizeClient(row.Client)
		if empty {
			notInformed += row.Count
			continue
		}
		key := clientCaseKey(label)
		if merged[key] == nil {
			merged[key] = map[string]int64{}
		}
		merged[key][label] += row.Count
	}
	entries := make([]clientEntry, 0, len(merged))
	for _, spellings := range merged {
		entry := clientEntry{}
		var best int64
		// Select by summed plays per trimmed spelling, then bytewise lexical order.
		for label, count := range spellings {
			entry.count += count
			if entry.label == "" || count > best || (count == best && label < entry.label) {
				entry.label, best = label, count
			}
		}
		entries = append(entries, entry)
	}
	// Deterministic order: count descending, then label ascending.
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].count != entries[j].count {
			return entries[i].count > entries[j].count
		}
		return entries[i].label < entries[j].label
	})
	for _, e := range entries {
		dist.Total += e.count
	}
	dist.Total += notInformed
	if dist.Total == 0 {
		return dist
	}
	dist.TotalPercent = 100
	share := func(count int64) float32 { return float32(100 * float64(count) / float64(dist.Total)) }
	sliceClasses := []string{"sw-c0", "sw-c1", "sw-c2", "sw-c3", "sw-c4"}
	x := 0.0
	addSlice := func(label string, count int64, class string, others int, uninformed bool) {
		width := 100 * float64(count) / float64(dist.Total)
		dist.Slices = append(dist.Slices, SoftwareSlice{
			Label: label, Count: count, Percent: share(count), Class: class,
			X: fmt.Sprintf("%.3f", x), Width: fmt.Sprintf("%.3f", width),
			OthersNames: others, NotInformed: uninformed,
		})
		x += width
	}
	for i, e := range entries {
		if i == 5 {
			break
		}
		addSlice(e.label, e.count, sliceClasses[i], 0, false)
	}
	if len(entries) > 5 {
		var others int64
		for _, e := range entries[5:] {
			others += e.count
		}
		// Not-informed is never folded into Others, avoiding the double count of AC #2.
		addSlice("", others, "sw-others", len(entries)-5, false)
	}
	if notInformed > 0 {
		addSlice("", notInformed, "sw-none", 0, true)
	}
	for _, e := range entries {
		dist.Table = append(dist.Table, SoftwareRow{Label: e.label, Count: e.count, Percent: share(e.count)})
	}
	if notInformed > 0 {
		dist.Table = append(dist.Table, SoftwareRow{Count: notInformed, Percent: share(notInformed), NotInformed: true})
	}
	return dist
}

// loadClientDistribution reads the declared client groups and builds the Home section.
// It does not depend on metadata enrichment: the client column exists on every final listen.
func (h *Pages) loadClientDistribution(ctx context.Context, p *LivePage) error {
	store, ok := h.store.(interface {
		ClientDistribution(context.Context, db.Timeframe) ([]db.ClientCount, error)
	})
	if !ok {
		return fmt.Errorf("client distribution store unavailable")
	}
	rows, err := store.ClientDistribution(ctx, p.Options.Timeframe)
	if err != nil {
		return err
	}
	p.Software = buildSoftwareDistribution(rows)
	p.Software.AllTime = p.Period == string(db.PeriodAllTime)
	return nil
}
