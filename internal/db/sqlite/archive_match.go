package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"
)

// This file recognizes archive listens a profile already has, and the catalog items of a file
// that correspond to items of that profile (ISSUE-252, decision-016). Everything is decided from
// the state before the restore writes; in doubt, the file item is kept apart.

// archiveCandidatesQuery seeks the profile's listens at the instants of a file.
const archiveCandidatesQuery = `SELECT l.event_id,l.track_id,l.listened_at,coalesce(a.namespace,?)
	FROM listens l INDEXED BY idx_listens_profile_listened_at
	LEFT JOIN archive_events a ON a.profile_id=l.profile_id AND a.event_id=l.event_id
	WHERE l.profile_id=? AND l.listened_at IN (SELECT value FROM json_each(?))`

// archiveIdentityQuery finds the local listen that already stands for one archive event.
const archiveIdentityQuery = `SELECT event_id FROM archive_events WHERE profile_id=? AND namespace=? AND source_event_id=?
	UNION ALL SELECT event_id FROM listens WHERE profile_id=? AND event_id=? AND ?=? LIMIT 1`

// archiveHistoryQuery reads the occurrences of one profile once per restore. An administrator also
// sees album tracks that nobody has listened to, as an upgraded Koito database can hold (second
// parameter); an owner never reaches beyond their own history.
const archiveHistoryQuery = `SELECT o.id,o.recording_id,coalesce(o.release_id,0),o.legacy_track_id IS NOT NULL,
	coalesce(o.presented_title,''),coalesce(o.track_mbid,''),coalesce(o.disc_number,0),coalesce(o.track_number,0),
	coalesce(r.musicbrainz_id,'')
	FROM (SELECT DISTINCT track_id AS id FROM listens INDEXED BY idx_listens_profile_track WHERE profile_id=?
		UNION ALL SELECT u.id FROM occurrences u WHERE ? AND u.legacy_track_id IS NOT NULL
			AND NOT EXISTS (SELECT 1 FROM listens WHERE track_id=u.id)) h
	CROSS JOIN occurrences o ON o.id=h.id
	CROSS JOIN recordings r ON r.id=o.recording_id
	ORDER BY o.id`

// Strength of a coincidence between a file listen and a stored one, strongest first.
const (
	sameArchiveTrack = 3 // The occurrence is already mapped, or has the same local ID.
	sameShownTitle   = 2
	knownAliasTitle  = 1
)

type localArtist struct {
	id    int64
	mbid  string
	names map[string]bool
}

type localCredit struct {
	artist *localArtist // Nil for a credit that names no catalog artist.
	names  map[string]bool
}

type localRelease struct {
	id      int64
	mbid    string
	names   map[string]bool
	artists []localCredit
}

type localTrack struct {
	id, recording            int64
	recordingMBID, trackMBID string
	disc, number             int
	shown                    string
	names                    map[string]bool
	credits                  []localCredit
	release                  *localRelease
}

// archiveHistory is the part of the catalog a restore may correspond to.
type archiveHistory struct {
	tracks         map[int64]*localTrack
	tracksByName   map[string][]*localTrack
	releasesByName map[string][]*localRelease
	artistsByName  map[string][]*localArtist
}

// archiveName compares names by their canonical Unicode form and single spaces; case is significant.
func archiveName(name string) string {
	return norm.NFC.String(strings.Join(strings.Fields(name), " "))
}

// primaryName is the name an archive item presents; its other aliases are never used as evidence.
func primaryName(aliases []models.Alias) string {
	for _, alias := range aliases {
		if alias.Primary {
			return archiveName(alias.Alias)
		}
	}
	return ""
}

// mbidConflict reports two stated identifiers that differ. A missing one proves nothing.
func mbidConflict(file *uuid.UUID, local string) bool {
	return file != nil && *file != uuid.Nil && local != "" && !strings.EqualFold(file.String(), local)
}

// assignable reports whether every left item can take a different compatible right item.
func assignable(left, right int, compatible func(l, r int) bool) bool {
	if left > right {
		return false
	}
	owner := make([]int, right)
	for i := range owner {
		owner[i] = -1
	}
	for l := range left {
		visited := make([]bool, right)
		var place func(int) bool
		place = func(l int) bool {
			for r := range right {
				if visited[r] || !compatible(l, r) {
					continue
				}
				visited[r] = true
				if owner[r] < 0 || place(owner[r]) {
					owner[r] = l
					return true
				}
			}
			return false
		}
		if !place(l) {
			return false
		}
	}
	return true
}

func creditCompatible(artist models.ArtistWithFullAliases, credit localCredit) bool {
	return credit.names[archiveName(artist.Name)] && (credit.artist == nil || !mbidConflict(artist.MbzID, credit.artist.mbid))
}

// pairArtists requires the same number of credits, matched one to one in any order.
func pairArtists(artists []models.ArtistWithFullAliases, credits []localCredit) bool {
	return len(artists) > 0 && len(artists) == len(credits) &&
		assignable(len(artists), len(credits), func(a, c int) bool { return creditCompatible(artists[a], credits[c]) })
}

// releaseArtistsAgree requires one non-empty album credit list to be contained in the other.
func releaseArtistsAgree(artists []models.ArtistWithFullAliases, credits []localCredit) bool {
	if len(artists) == 0 || len(credits) == 0 {
		return false
	}
	if len(artists) > len(credits) {
		return assignable(len(credits), len(artists), func(c, a int) bool { return creditCompatible(artists[a], credits[c]) })
	}
	return assignable(len(artists), len(credits), func(a, c int) bool { return creditCompatible(artists[a], credits[c]) })
}

// listenStrength compares track and artists only: the album is not part of a coincidence.
func listenStrength(item *db.ExportItem, track *localTrack) int {
	title := primaryName(item.TrackAliases)
	if !track.names[title] || mbidConflict(item.TrackMbid, track.recordingMBID) {
		return 0
	}
	if !pairArtists(item.Artists, track.credits) {
		return 0
	}
	if title == track.shown {
		return sameShownTitle
	}
	return knownAliasTitle
}

func releaseCompatible(item *db.ExportItem, release *localRelease) bool {
	if item.ReleaseID == 0 || release == nil {
		return item.ReleaseID == 0 && release == nil
	}
	return release.names[primaryName(item.ReleaseAliases)] && !mbidConflict(item.ReleaseMbid, release.mbid)
}

// trackCompatible decides catalog reuse, which also requires the same album and position.
func trackCompatible(item *db.ExportItem, track *localTrack) bool {
	differs := func(file, local int) bool { return file > 0 && local > 0 && file != local }
	return listenStrength(item, track) > 0 && releaseCompatible(item, track.release) &&
		(item.TrackReference == "" || track.trackMBID == "" || strings.EqualFold(item.TrackReference, track.trackMBID)) &&
		!differs(item.DiscNumber, track.disc) && !differs(item.TrackNumber, track.number)
}

// queryEach runs one query and closes its rows before the caller issues the next one.
func queryEach(ctx context.Context, tx archiveTx, scan func(*sql.Rows) error, query string, args ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// loadArchiveHistory reads names the destination may use: never another profile's imported aliases,
// and imported secondary aliases stay display-only, as in ingestion.
func loadArchiveHistory(ctx context.Context, tx archiveTx, profile int32) (*archiveHistory, error) {
	h := &archiveHistory{tracks: map[int64]*localTrack{}, tracksByName: map[string][]*localTrack{},
		releasesByName: map[string][]*localRelease{}, artistsByName: map[string][]*localArtist{}}
	own := fmt.Sprintf("%s%d", db.ImportedAliasPrefix, profile)
	eligible := func(source string, primary bool) bool {
		return !strings.HasPrefix(source, db.ImportedAliasPrefix) || (primary && source == own)
	}
	var ordered []*localTrack
	var trackIDs, releaseIDs []int64
	bridged := map[int64]bool{}
	releaseOf := map[int64]int64{}
	releases := map[int64]*localRelease{}
	if err := queryEach(ctx, tx, func(rows *sql.Rows) error {
		track := &localTrack{names: map[string]bool{}}
		var release int64
		var legacy bool
		if err := rows.Scan(&track.id, &track.recording, &release, &legacy, &track.shown, &track.trackMBID,
			&track.disc, &track.number, &track.recordingMBID); err != nil {
			return err
		}
		track.shown = archiveName(track.shown)
		if track.shown != "" {
			track.names[track.shown] = true
		}
		h.tracks[track.id] = track
		ordered = append(ordered, track)
		trackIDs = append(trackIDs, track.id)
		bridged[track.id] = legacy
		if release != 0 {
			releaseOf[track.id] = release
			if releases[release] == nil {
				releases[release] = &localRelease{id: release, names: map[string]bool{}}
				releaseIDs = append(releaseIDs, release)
			}
		}
		return nil
	}, archiveHistoryQuery, profile, db.ImportedCatalogProfile(ctx) == 0); err != nil {
		return nil, err
	}
	if len(ordered) == 0 {
		return h, nil
	}
	tracksJSON, err := json.Marshal(trackIDs)
	if err != nil {
		return nil, err
	}
	releasesJSON, err := json.Marshal(releaseIDs)
	if err != nil {
		return nil, err
	}
	// aliases passes on the names of the listed items that this destination may match.
	aliases := func(table, column, ids string, add func(id int64, name string, primary bool)) error {
		return queryEach(ctx, tx, func(rows *sql.Rows) error {
			var id int64
			var alias, source string
			var primary bool
			if err := rows.Scan(&id, &alias, &source, &primary); err != nil {
				return err
			}
			if name := archiveName(alias); name != "" && eligible(source, primary) {
				add(id, name, primary)
			}
			return nil
		}, `SELECT `+column+`,alias,source,is_primary FROM `+table+` WHERE `+column+` IN (SELECT value FROM json_each(?)) ORDER BY `+column+`,alias`, ids)
	}
	if err := aliases("track_aliases", "track_id", string(tracksJSON), func(id int64, name string, primary bool) {
		track := h.tracks[id]
		track.names[name] = true
		// A presented title, when stored, replaces the primary alias.
		if primary && track.shown == "" {
			track.shown = name
		}
	}); err != nil {
		return nil, err
	}

	// Credits are collected before the artists they point to are read.
	type link struct {
		owner, artist int64
		name          string
	}
	var trackLinks, releaseLinks []link
	artists := map[int64]*localArtist{}
	var artistIDs []int64
	collect := func(into *[]link, named bool, keep func(int64) bool) func(*sql.Rows) error {
		return func(rows *sql.Rows) error {
			var l link
			dest := []any{&l.owner, &l.artist}
			if named {
				dest = append(dest, &l.name)
			}
			if err := rows.Scan(dest...); err != nil {
				return err
			}
			if !keep(l.owner) {
				return nil
			}
			if l.artist != 0 && artists[l.artist] == nil {
				artists[l.artist] = &localArtist{id: l.artist, names: map[string]bool{}}
				artistIDs = append(artistIDs, l.artist)
			}
			*into = append(*into, l)
			return nil
		}
	}
	// Bridged occurrences are credited in artist_tracks, standalone ones in occurrence_credits.
	if err := queryEach(ctx, tx, collect(&trackLinks, false, func(id int64) bool { return bridged[id] }),
		`SELECT track_id,artist_id FROM artist_tracks WHERE track_id IN (SELECT value FROM json_each(?)) ORDER BY track_id,artist_id`, string(tracksJSON)); err != nil {
		return nil, err
	}
	if err := queryEach(ctx, tx, collect(&trackLinks, true, func(id int64) bool { return !bridged[id] }),
		`SELECT occurrence_id,coalesce(artist_id,0),name FROM occurrence_credits WHERE occurrence_id IN (SELECT value FROM json_each(?)) ORDER BY occurrence_id,position`, string(tracksJSON)); err != nil {
		return nil, err
	}
	if err := queryEach(ctx, tx, collect(&releaseLinks, false, func(int64) bool { return true }),
		`SELECT release_id,artist_id FROM artist_releases WHERE release_id IN (SELECT value FROM json_each(?)) ORDER BY release_id,artist_id`, string(releasesJSON)); err != nil {
		return nil, err
	}
	artistsJSON, err := json.Marshal(artistIDs)
	if err != nil {
		return nil, err
	}
	mbids := func(table, ids string, set func(id int64, mbid string)) error {
		return queryEach(ctx, tx, func(rows *sql.Rows) error {
			var id int64
			var mbid string
			if err := rows.Scan(&id, &mbid); err != nil {
				return err
			}
			set(id, mbid)
			return nil
		}, `SELECT id,coalesce(musicbrainz_id,'') FROM `+table+` WHERE id IN (SELECT value FROM json_each(?))`, ids)
	}
	if err := mbids("artists", string(artistsJSON), func(id int64, mbid string) { artists[id].mbid = mbid }); err != nil {
		return nil, err
	}
	if err := aliases("artist_aliases", "artist_id", string(artistsJSON), func(id int64, name string, _ bool) {
		if !artists[id].names[name] {
			artists[id].names[name] = true
			h.artistsByName[name] = append(h.artistsByName[name], artists[id])
		}
	}); err != nil {
		return nil, err
	}
	if err := mbids("releases", string(releasesJSON), func(id int64, mbid string) { releases[id].mbid = mbid }); err != nil {
		return nil, err
	}
	if err := aliases("release_aliases", "release_id", string(releasesJSON), func(id int64, name string, _ bool) {
		if !releases[id].names[name] {
			releases[id].names[name] = true
			h.releasesByName[name] = append(h.releasesByName[name], releases[id])
		}
	}); err != nil {
		return nil, err
	}
	for _, l := range trackLinks {
		credit := localCredit{artist: artists[l.artist], names: map[string]bool{}}
		if credit.artist != nil {
			credit.names = credit.artist.names
		}
		// A standalone credit also keeps the spelling it was stored with.
		if name := archiveName(l.name); name != "" {
			names := map[string]bool{name: true}
			for alias := range credit.names {
				names[alias] = true
			}
			credit.names = names
		}
		h.tracks[l.owner].credits = append(h.tracks[l.owner].credits, credit)
	}
	for _, l := range releaseLinks {
		artist := artists[l.artist]
		releases[l.owner].artists = append(releases[l.owner].artists, localCredit{artist: artist, names: artist.names})
	}
	for _, track := range ordered {
		track.release = releases[releaseOf[track.id]]
		for name := range track.names {
			h.tracksByName[name] = append(h.tracksByName[name], track)
		}
	}
	return h, nil
}

// archiveSource identifies a catalog item as its origin numbers it.
type archiveSource struct {
	namespace, table string
	id               int64
}

type archiveTarget struct {
	namespace, table string
	local            int64
}

// archiveProposals collects the local items each source item could be. One local item proposed for
// two source items of the same origin joins neither of them.
type archiveProposals struct {
	locals  map[archiveSource]map[int64]bool
	sources map[archiveTarget]map[int64]bool
	pending []archiveSource
}

func (p *archiveProposals) add(source archiveSource, local int64) {
	if source.id <= 0 || local <= 0 {
		return
	}
	if p.locals[source] == nil {
		p.locals[source] = map[int64]bool{}
		p.pending = append(p.pending, source)
	}
	p.locals[source][local] = true
	target := archiveTarget{source.namespace, source.table, local}
	if p.sources[target] == nil {
		p.sources[target] = map[int64]bool{}
	}
	p.sources[target][source.id] = true
}

type archiveMatcher struct {
	tx             archiveTx
	profile        int32
	localNamespace string
	mapped         map[archiveSource]int64
}

func (m *archiveMatcher) catalog(namespace string) archiveCatalog {
	return archiveCatalog{tx: m.tx, profile: m.profile, namespace: namespace, localNamespace: m.localNamespace}
}

// live returns the destination's existing mapping of a source item, or zero.
func (m *archiveMatcher) live(ctx context.Context, source archiveSource) (int64, error) {
	if local, ok := m.mapped[source]; ok {
		return local, nil
	}
	local, err := m.catalog(source.namespace).ownMapping(ctx, source.table, source.id)
	if errors.Is(err, sql.ErrNoRows) {
		local, err = 0, nil
	}
	if err == nil {
		m.mapped[source] = local
	}
	return local, err
}

// accept records the unambiguous pending proposals without replacing any live mapping. They are
// untrusted: a match found in one profile's history is not shared with other destinations.
func (m *archiveMatcher) accept(ctx context.Context, p *archiveProposals) error {
	pending := p.pending
	p.pending = nil
	for _, source := range pending {
		if len(p.locals[source]) != 1 {
			continue
		}
		var local int64
		for id := range p.locals[source] {
			local = id
		}
		if len(p.sources[archiveTarget{source.namespace, source.table, local}]) != 1 {
			continue
		}
		existing, err := m.live(ctx, source)
		if err != nil {
			return err
		}
		if existing != 0 {
			continue
		}
		var claimed bool
		if err := m.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM archive_catalog
			WHERE kind=? AND local_id=? AND namespace=? AND source_id<>? AND (profile_id=? OR trusted=1))`,
			source.table, local, source.namespace, source.id, m.profile).Scan(&claimed); err != nil {
			return err
		}
		if claimed {
			continue
		}
		if err := m.catalog(source.namespace).saveMapping(ctx, source.table, source.id, local, false); err != nil {
			return err
		}
		m.mapped[source] = local
	}
	return nil
}

// recognizeIdentities flags events already known by their archive identity and returns the local
// listens they stand for, which no other file listen may claim.
func (m *archiveMatcher) recognizeIdentities(ctx context.Context, items []*db.ExportItem, known []bool) (map[string]bool, error) {
	stmt, err := m.tx.PrepareContext(ctx, archiveIdentityQuery)
	if err != nil {
		return nil, err
	}
	defer stmt.Close()
	consumed := map[string]bool{}
	seen := map[[2]string]bool{}
	for i, item := range items {
		identity := [2]string{item.EventNamespace, item.EventID}
		if seen[identity] {
			known[i] = true
			continue
		}
		seen[identity] = true
		var event string
		err := stmt.QueryRowContext(ctx, m.profile, item.EventNamespace, item.EventID,
			m.profile, item.EventID, item.EventNamespace, m.localNamespace).Scan(&event)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		known[i], consumed[event] = true, true
	}
	return consumed, nil
}

type archiveListen struct {
	event, namespace string
	track            int64
	used             bool
}

type archivePair struct {
	item  *db.ExportItem
	track *localTrack
}

// recognizeContent matches the remaining file listens to stored ones at the same instant, one to
// one. A stored listen from the same origin as the item is a different event of that origin.
func (m *archiveMatcher) recognizeContent(ctx context.Context, items []*db.ExportItem, known []bool, consumed map[string]bool, history *archiveHistory) ([]archivePair, error) {
	var instants []int64
	for i, item := range items {
		if !known[i] {
			instants = append(instants, item.ListenedAt.Unix())
		}
	}
	slices.Sort(instants)
	encoded, err := json.Marshal(slices.Compact(instants))
	if err != nil {
		return nil, err
	}
	stored := map[int64][]*archiveListen{}
	if err := queryEach(ctx, m.tx, func(rows *sql.Rows) error {
		var listen archiveListen
		var at int64
		if err := rows.Scan(&listen.event, &listen.track, &at, &listen.namespace); err != nil {
			return err
		}
		if !consumed[listen.event] {
			stored[at] = append(stored[at], &listen)
		}
		return nil
	}, archiveCandidatesQuery, m.localNamespace, m.profile, string(encoded)); err != nil {
		return nil, err
	}
	for _, listens := range stored {
		slices.SortFunc(listens, func(a, b *archiveListen) int { return strings.Compare(a.event, b.event) })
	}
	var pairs []archivePair
	// Stronger evidence claims its listens first, so a weaker alias match cannot take them.
	for strength := sameArchiveTrack; strength >= knownAliasTitle; strength-- {
		for i, item := range items {
			if known[i] {
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			for _, listen := range stored[item.ListenedAt.Unix()] {
				if listen.used || listen.namespace == item.EventNamespace {
					continue
				}
				track := history.tracks[listen.track]
				if track == nil {
					continue
				}
				if strength == sameArchiveTrack {
					local := int64(item.TrackID)
					if item.CatalogNamespace != m.localNamespace {
						local, err = m.live(ctx, archiveSource{item.CatalogNamespace, "occurrences", int64(item.TrackID)})
						if err != nil {
							return nil, err
						}
					}
					if local != track.id {
						continue
					}
				} else if listenStrength(item, track) != strength {
					continue
				}
				known[i], listen.used = true, true
				pairs = append(pairs, archivePair{item, track})
				break
			}
		}
	}
	return pairs, nil
}

// mapCatalog records which candidate items the file's catalog corresponds to:
// first those proved by coincident listens, then those with a single candidate by name.
// Items of the local namespace keep their local ID as the only authority.
func (m *archiveMatcher) mapCatalog(ctx context.Context, items []*db.ExportItem, known []bool, pairs []archivePair, history *archiveHistory) error {
	trusted := db.ImportedCatalogProfile(ctx) == 0
	proposals := &archiveProposals{locals: map[archiveSource]map[int64]bool{}, sources: map[archiveTarget]map[int64]bool{}}
	source := func(item *db.ExportItem, table string, id int64) archiveSource {
		return archiveSource{item.CatalogNamespace, table, id}
	}
	// related derives the items that a corresponding listen or occurrence also identifies.
	related := func(pair archivePair) {
		item, track := pair.item, pair.track
		if item.CatalogNamespace == m.localNamespace {
			return
		}
		// Owners never join a shared recording that was only inferred from names.
		if trusted && trackCompatible(item, track) {
			proposals.add(source(item, "recordings", item.RecordingID), track.recording)
		}
		if item.ReleaseID != 0 && releaseCompatible(item, track.release) {
			proposals.add(source(item, "releases", int64(item.ReleaseID)), track.release.id)
		}
		if !pairArtists(item.Artists, track.credits) {
			return
		}
		// Every compatible credit is proposed: an artist two credits could be stays unmapped.
		for _, artist := range item.Artists {
			for _, credit := range track.credits {
				if credit.artist != nil && creditCompatible(artist, credit) {
					proposals.add(source(item, "artists", int64(artist.ID)), credit.artist.id)
				}
			}
		}
	}

	// Occurrences proved by listens come before occurrences found by name.
	for _, pair := range pairs {
		if pair.item.CatalogNamespace != m.localNamespace && trackCompatible(pair.item, pair.track) {
			proposals.add(source(pair.item, "occurrences", int64(pair.item.TrackID)), pair.track.id)
		}
	}
	proved := proposals.pending
	if err := m.accept(ctx, proposals); err != nil {
		return err
	}
	// The first item of each remaining source occurrence is the one it would be created from.
	var unproved []*db.ExportItem
	seen := map[archiveSource]bool{}
	for _, s := range proved {
		seen[s] = true
	}
	for i, item := range items {
		s := source(item, "occurrences", int64(item.TrackID))
		if known[i] || item.CatalogNamespace == m.localNamespace || seen[s] {
			continue
		}
		seen[s] = true
		unproved = append(unproved, item)
		// A source already mapped does not compete for other local occurrences.
		if local, err := m.live(ctx, s); err != nil {
			return err
		} else if local != 0 {
			continue
		}
		for _, track := range history.tracksByName[primaryName(item.TrackAliases)] {
			if trackCompatible(item, track) {
				proposals.add(s, track.id)
			}
		}
	}
	if err := m.accept(ctx, proposals); err != nil {
		return err
	}

	// Albums, artists and recordings follow the listens and occurrences that matched.
	for _, pair := range pairs {
		related(pair)
	}
	var created []*db.ExportItem
	for _, item := range unproved {
		local, err := m.live(ctx, source(item, "occurrences", int64(item.TrackID)))
		if err != nil {
			return err
		}
		if track := history.tracks[local]; track != nil {
			related(archivePair{item, track})
		} else if local == 0 {
			created = append(created, item)
		}
	}
	if err := m.accept(ctx, proposals); err != nil {
		return err
	}

	// Only items that will create an occurrence need albums and artists matched by name.
	evidenced := map[archiveSource]bool{}
	for s := range proposals.locals {
		evidenced[s] = true
	}
	// A canonical MBID the administrator can already resolve takes precedence over a name.
	claimedByMBID := func(table string, mbid *uuid.UUID) (bool, error) {
		if !trusted || mbid == nil || *mbid == uuid.Nil {
			return false, nil
		}
		var found bool
		err := m.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+table+` WHERE musicbrainz_id=?)`, mbid.String()).Scan(&found)
		return found, err
	}
	for _, item := range created {
		if item.ReleaseID != 0 {
			s := source(item, "releases", int64(item.ReleaseID))
			found, err := claimedByMBID("releases", item.ReleaseMbid)
			if err != nil {
				return err
			}
			if !evidenced[s] && !found {
				for _, release := range history.releasesByName[primaryName(item.ReleaseAliases)] {
					if releaseCompatible(item, release) && releaseArtistsAgree(item.ReleaseArtists, release.artists) {
						proposals.add(s, release.id)
					}
				}
			}
		}
		for _, artist := range slices.Concat(item.Artists, item.ReleaseArtists) {
			s := source(item, "artists", int64(artist.ID))
			if artist.ID <= 0 || evidenced[s] {
				continue
			}
			var global *uuid.UUID
			if artist.MBIDSource == "" {
				global = artist.MbzID
			}
			found, err := claimedByMBID("artists", global)
			if err != nil {
				return err
			}
			if found {
				continue
			}
			for _, local := range history.artistsByName[archiveName(artist.Name)] {
				if !mbidConflict(artist.MbzID, local.mbid) {
					proposals.add(s, local.id)
				}
			}
		}
	}
	return m.accept(ctx, proposals)
}

// matchArchive returns which file listens are already in the profile and saves the catalog
// correspondences that the remaining ones will be written with.
func matchArchive(ctx context.Context, tx archiveTx, profile int32, localNamespace string, items []*db.ExportItem) ([]bool, error) {
	m := &archiveMatcher{tx: tx, profile: profile, localNamespace: localNamespace, mapped: map[archiveSource]int64{}}
	known := make([]bool, len(items))
	consumed, err := m.recognizeIdentities(ctx, items, known)
	if err != nil || !slices.Contains(known, false) {
		return known, err
	}
	history, err := loadArchiveHistory(ctx, tx, profile)
	// With no candidates there is nothing to correspond to: the file is restored as it is.
	if err != nil || len(history.tracks) == 0 {
		return known, err
	}
	pairs, err := m.recognizeContent(ctx, items, known, consumed, history)
	if err != nil {
		return nil, err
	}
	return known, m.mapCatalog(ctx, items, known, pairs, history)
}
