package webui

import (
	"context"
	"time"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/logger"
	"github.com/ebrgr/tunetrail/internal/models"
)

// loadHome shares one aggregate statement between the clock and listening fingerprint.
func (h *Pages) loadHome(ctx context.Context, p *LivePage) {
	fail := func(key string, err error) bool {
		if err == nil {
			return false
		}
		p.Errors[key] = true
		logger.FromContext(ctx).Err(err).Msgf("HTML home %s failed", key)
		return true
	}
	loc := p.Options.Timeframe.Timezone
	all := db.Timeframe{Period: db.PeriodAllTime, Timezone: loc}
	var err error
	// Freeze the selected interval once for counts, streaks and rankings.
	now := h.options.Now().In(loc)
	from, to := db.TimeframeToTimeRangeAt(db.Timeframe{Period: db.Period(p.Period), Timezone: loc}, now)
	// #56: an unchanged history answers a repeated all-time Home without its aggregates. The
	// generation is pinned here, before the first read of the page.
	if store, ok := h.store.(interface {
		ReuseReads(context.Context) context.Context
	}); ok && p.Period == string(db.PeriodAllTime) {
		ctx = store.ReuseReads(ctx)
	}
	p.Options.Timeframe = db.Timeframe{Period: db.Period(p.Period), From: from.Truncate(time.Second), To: to.Truncate(time.Second), Timezone: loc, Resolved: true}
	// ISSUE-359: a section hidden by the owner is neither queried nor rendered.
	metadata := p.Shows(models.HomeMetadata)
	// Share current and previous activity across KPIs and metadata.
	tf := p.Options.Timeframe
	quick := p.Shows(models.HomeQuickFacts)
	comparison := p.Shows(models.HomePeriodComparison)
	var items, priorItems []db.ListenActivityItem
	var periodListens int64
	countOK := false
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
	previousOK := true
	if comparison && comparable && quick && countOK {
		priorItems, err = h.store.GetListenActivity(ctx, db.ListenActivityOpts{Timeframe: &cmp.Previous, Timezone: loc, Step: db.StepDay})
		previousOK = !fail("comparison", err)
	}
	if quick && countOK {
		// A non-nil empty slice means the shared read succeeded without activity.
		if items == nil {
			items = []db.ListenActivityItem{}
		}
		if priorItems == nil {
			priorItems = []db.ListenActivityItem{}
		}
		p.KPIs, _, err = readHomeKPIsWithActivity(ctx, h.store, tf, items, priorItems, comparison && previousOK)
		fail("kpis", err)
	}
	if metadata {
		enabled, enabledErr := h.metadataEnabled(ctx)
		if !fail("metadata", enabledErr) {
			p.MetadataDisabled = !enabled
			if enabled && countOK {
				fail("metadata", h.loadMetadataGraphs(ctx, p, periodListens))
			}
		}
	}
	// ISSUE-302: the client distribution reads listens.client directly and is independent
	// of enrichment and of the KPI result; a private profile keeps its own slice only.
	if p.Shows(models.HomeSoftware) {
		fail("software", h.loadClientDistribution(ctx, p))
	}
	// Share the personal aggregate among hours, radar and facts.
	// Discovery is shared by the radar and the first-heard-artist fact outside All.
	hours, fingerprint := p.Shows(models.HomeHours), p.Shows(models.HomeFingerprint)
	facts := p.Shows(models.HomePeriodFacts)
	if hours || fingerprint || facts {
		aggregates, fingerprintErr := h.store.GetListeningFingerprint(ctx, p.Options.Timeframe, fingerprint || (facts && tf.Period != db.PeriodAllTime))
		if fail("hours", fingerprintErr) {
			if facts {
				p.Errors["period_facts"] = true
			}
		} else {
			if hours {
				p.Hours = buildHourGraph(aggregates.Hours)
			}
			if facts {
				p.PeriodFacts = buildHomePeriodFacts(aggregates, tf.Period)
			}
			if fingerprint {
				p.HomeRadar, err = h.readHomeRadar(ctx, int32(p.Profile.ID), aggregates, tf, now)
				fail("reference", err)
			}
		}
	}
	// Secondary facts retain their historical universe below the period cards.
	p.Stats, err = listening.ReadStatsAt(ctx, h.store, all, now)
	fail("stats", err)
	// Permanent awards are evaluated only after historical statistics succeed.
	if !p.Errors["stats"] && p.Shows(models.HomeMilestones) {
		if awardErr := h.loadMilestones(ctx, p, loc, now); awardErr != nil {
			fail("awards", awardErr)
		}
	}
	// ISSUE-301: fewer than ten listens cannot produce a suggestion.
	if p.Shows(models.HomeRediscovery) && (p.Errors["stats"] || p.Stats.ListenCount >= 10) {
		fail("rediscovery", h.loadRediscovery(ctx, p, now))
	}
	p.Activity, err = readActivity(ctx, h.store, db.ListenActivityOpts{Timezone: loc}, p.WeekStart, now)
	fail("activity", err)
	for _, kind := range []string{"artists", "albums", "tracks"} {
		o := db.GetItemsOpts{Page: 1, Limit: 5, Timeframe: p.Options.Timeframe}
		if kind == "tracks" {
			o.Limit = 10
		}
		items, _, err := h.ranking(ctx, p.Profile.Slug, kind, o)
		bad := fail(kind, err)
		q := "?period=" + p.Period
		card := Card{Kind: kind, Title: translated(p.Locale, "card."+kind, "Top "+kind), URL: "/" + p.Profile.Slug + "/chart/top/" + kind + q, Items: items, Error: bad}
		// Preserve the original track-only comparison; cover cards never request previous positions.
		if cmp, ok := db.ComparisonRanges(p.Options.Timeframe, now); ok && comparison && kind == "tracks" && !bad {
			card.Comparison = h.compareRanking(ctx, kind, o, cmp, card.Items, p.Locale)
		}
		p.Cards = append(p.Cards, card)
	}
	recent, err := h.store.GetListensPaginated(ctx, db.GetItemsOpts{Page: 1, Limit: 28, Timeframe: all})
	if !fail("listens", err) {
		p.Listens = h.listens(p.Profile.Slug, recent.Items, loc, p.Locale)
		p.HistoryMore = recent.HasNextPage
	}
	// Read the token and submitted fields from the same cached playback snapshot.
	playing, err := listening.ReadNowPlaying(ctx, h.store)
	p.PlayingToken = playing.Token
	if !fail("playing", err) && playing.CurrentlyPlaying {
		item := playingItem(p.Profile.Slug, playing)
		// ISSUE-366: the cover colour of the block, for the themes that support it.
		item.Accent = playingAccent(ctx, item.Image.Small)
		p.Playing = &item
	}
}
