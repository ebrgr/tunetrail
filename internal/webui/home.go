package webui

import (
	"context"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/models"
)

// loadHome shares one aggregate statement between the clock and listening fingerprint. Reads that
// do not use each other's results run together (#108); the sections below are in page order.
func (h *Pages) loadHome(ctx context.Context, p *LivePage) {
	fail := func(key string, err error) bool {
		if err == nil {
			return false
		}
		failHome(ctx, p, key, err)
		return true
	}
	loc := p.Options.Timeframe.Timezone
	all := db.Timeframe{Period: db.PeriodAllTime, Timezone: loc}
	var err error
	// Freeze the selected interval once for counts, streaks and rankings.
	now := h.options.Now().In(loc)
	from, to := db.TimeframeToTimeRangeAt(db.Timeframe{Period: db.Period(p.Period), Timezone: loc}, now)
	// #56: an unchanged history answers a repeated all-time Home without its aggregates. The
	// generation is pinned here, before the first read of the page, and every section shares it.
	if store, ok := h.store.(ReadReuser); ok && p.Period == string(db.PeriodAllTime) {
		ctx = store.ReuseReads(ctx)
	}
	p.Options.Timeframe = db.Timeframe{Period: db.Period(p.Period), From: from.Truncate(time.Second), To: to.Truncate(time.Second), Timezone: loc, Resolved: true}
	// ISSUE-359: a section hidden by the owner is neither queried nor rendered.
	metadata := p.Shows(models.HomeMetadata)
	// Share current and previous activity across KPIs and metadata.
	tf := p.Options.Timeframe
	quick := p.Shows(models.HomeQuickFacts)
	comparison := p.Shows(models.HomePeriodComparison)
	var items []db.ListenActivityItem
	var periodListens int64
	countOK := false
	// The KPIs and the metadata both need this read, so it comes before the sections.
	if quick || metadata {
		items, err = h.store.GetListenActivity(ctx, db.ListenActivityOpts{Timeframe: &tf, Timezone: loc, Step: db.StepDay})
		countOK = !fail("kpis", err)
		if !countOK && metadata {
			p.Errors["metadata"] = true
		}
		if countOK {
			for _, item := range items {
				periodListens += item.Listens
			}
		}
	}
	cmp, comparable := db.ComparisonRanges(tf, now)
	var sections []*homeSection
	section := func(load func(own *LivePage, fail homeFail), keep func(own *LivePage)) {
		sections = append(sections, &homeSection{load: load, keep: keep})
	}
	if quick && countOK {
		section(func(own *LivePage, fail homeFail) {
			// A non-nil empty slice means the shared read succeeded without activity.
			current, prior := items, []db.ListenActivityItem{}
			if current == nil {
				current = []db.ListenActivityItem{}
			}
			previousOK := true
			if comparison && comparable {
				read, err := h.store.GetListenActivity(ctx, db.ListenActivityOpts{Timeframe: &cmp.Previous, Timezone: loc, Step: db.StepDay})
				previousOK = !fail("comparison", err)
				if read != nil {
					prior = read
				}
			}
			var err error
			own.KPIs, _, err = readHomeKPIsWithActivity(ctx, h.store, tf, current, prior, comparison && previousOK)
			fail("kpis", err)
		}, func(own *LivePage) { p.KPIs = own.KPIs })
	}
	if metadata {
		section(func(own *LivePage, fail homeFail) {
			enabled, err := h.metadataEnabled(ctx)
			if !fail("metadata", err) {
				own.MetadataDisabled = !enabled
				if enabled && countOK {
					fail("metadata", h.loadMetadataGraphs(ctx, own, periodListens))
				}
			}
		}, func(own *LivePage) { p.MetadataDisabled, p.MetadataGraphs = own.MetadataDisabled, own.MetadataGraphs })
	}
	// ISSUE-302: the client distribution reads listens.client directly and is independent
	// of enrichment and of the KPI result; a private profile keeps its own slice only.
	if p.Shows(models.HomeSoftware) {
		section(func(own *LivePage, fail homeFail) {
			fail("software", h.loadClientDistribution(ctx, own))
		}, func(own *LivePage) { p.Software = own.Software })
	}
	// Share the personal aggregate among hours, radar and facts.
	// Discovery is shared by the radar and the first-heard-artist fact outside All.
	hours, fingerprint := p.Shows(models.HomeHours), p.Shows(models.HomeFingerprint)
	facts := p.Shows(models.HomePeriodFacts)
	if hours || fingerprint || facts {
		section(func(own *LivePage, fail homeFail) {
			aggregates, err := h.store.GetListeningFingerprint(ctx, tf, fingerprint || (facts && tf.Period != db.PeriodAllTime))
			if fail("hours", err) {
				if facts {
					own.Errors["period_facts"] = true
				}
				return
			}
			if hours {
				own.Hours = buildHourGraph(aggregates.Hours)
			}
			if facts {
				own.PeriodFacts = buildHomePeriodFacts(aggregates, tf.Period)
			}
			if fingerprint {
				own.HomeRadar, err = h.readHomeRadar(ctx, int32(p.Profile.ID), aggregates, tf, now)
				fail("reference", err)
			}
		}, func(own *LivePage) { p.Hours, p.PeriodFacts, p.HomeRadar = own.Hours, own.PeriodFacts, own.HomeRadar })
	}
	// Awards and rediscovery use the statistics, so the three stay in sequence.
	section(func(own *LivePage, fail homeFail) {
		// Secondary facts retain their historical universe below the period cards.
		var err error
		own.Stats, err = listening.ReadStatsAt(ctx, h.store, all, now)
		statsFailed := fail("stats", err)
		// Permanent awards are evaluated only after historical statistics succeed.
		if !statsFailed && own.Shows(models.HomeMilestones) {
			fail("awards", h.loadMilestones(ctx, own, loc, now))
		}
		// ISSUE-301: fewer than ten listens cannot produce a suggestion.
		if own.Shows(models.HomeRediscovery) && (statsFailed || own.Stats.ListenCount >= 10) {
			fail("rediscovery", h.loadRediscovery(ctx, own, now))
		}
	}, func(own *LivePage) {
		p.Stats, p.Milestones, p.Awards, p.Rediscovery = own.Stats, own.Milestones, own.Awards, own.Rediscovery
	})
	section(func(own *LivePage, fail homeFail) {
		var err error
		own.Activity, err = readActivity(ctx, h.store, db.ListenActivityOpts{Timezone: loc}, own.WeekStart, now)
		fail("activity", err)
	}, func(own *LivePage) { p.Activity = own.Activity })
	for _, kind := range []string{"artists", "albums", "tracks"} {
		var comparisonErr error
		section(func(own *LivePage, fail homeFail) {
			o := db.GetItemsOpts{Page: 1, Limit: 5, Timeframe: tf}
			if kind == "tracks" {
				o.Limit = 10
			}
			items, _, err := h.ranking(ctx, own.Profile.Slug, kind, o)
			bad := fail(kind, err)
			q := "?period=" + own.Period
			card := Card{Kind: kind, Title: translated(own.Locale, "card."+kind, "Top "+kind), URL: "/" + own.Profile.Slug + "/chart/top/" + kind + q, Items: items, Error: bad}
			// Preserve the original track-only comparison; cover cards never request previous positions.
			if comparable && comparison && kind == "tracks" && !bad {
				card.Comparison, comparisonErr = h.readRankComparison(ctx, kind, o, cmp, card.Items, own.Locale)
			}
			own.Cards = []Card{card}
		}, func(own *LivePage) {
			p.Cards = append(p.Cards, own.Cards...)
			logRankComparison(ctx, kind, comparisonErr)
		})
	}
	section(func(own *LivePage, fail homeFail) {
		recent, err := h.store.GetListensPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: 28, Timeframe: all})
		if !fail("listens", err) {
			own.Listens = h.listens(own.Profile.Slug, recent.Items, loc, own.Locale)
			own.HistoryMore = recent.HasNextPage
		}
	}, func(own *LivePage) { p.Listens, p.HistoryMore = own.Listens, own.HistoryMore })
	h.loadHomeSections(ctx, p, sections)
	// Read the token and submitted fields from the same cached playback snapshot.
	playing, err := listening.ReadNowPlaying(ctx, h.store)
	p.PlayingToken = playing.Token
	if !fail("playing", err) && playing.CurrentlyPlaying {
		item := playingItem(p.Profile.Slug, playing)
		// ISSUE-366: the cover colour of the block, for the themes that support it.
		item.Accent = h.playingAccent(ctx, item.Image.Small)
		p.Playing = &item
	}
}
