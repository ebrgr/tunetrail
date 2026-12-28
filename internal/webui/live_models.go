package webui

import (
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/ebrgr/tunetrail/internal/admin"
	"github.com/ebrgr/tunetrail/internal/db"
	"github.com/ebrgr/tunetrail/internal/listening"
	"github.com/ebrgr/tunetrail/internal/milestones"
	"github.com/ebrgr/tunetrail/internal/models"
	"github.com/ebrgr/tunetrail/internal/webassets"
)

type Link struct{ Label, URL string }
type PeriodLink struct{ Key, Label, URL string }
type TrackGroupLink struct {
	Link
	Current bool
}
type Item struct {
	Favorite, Unheard bool
	ID                int32
	Rank, Count       int64
	Title, URL        string
	Image             models.ImageList
	Artists           []Link
	Various           bool
	Release           string
	ShowRelease       bool
	Album             string
	Duration          string
	// Accent holds the three colours of the cover for the "Now playing" block; the
	// browser adjusts them to the active theme (ISSUE-366, ISSUE-391).
	Accent string
	// Change is nil when the ranking is not compared with a previous period.
	Change *RankChange
}
type ListenView struct {
	EventID     string
	Item        Item
	Time        time.Time
	Unix        int64
	Relative    string
	ManageURL   string
	FavoriteURL string
	ReturnURL   string
}
type Card struct {
	Kind       string
	Title, URL string
	Items      []Item
	Error      bool
	Comparison *RankComparison
}
type Pager struct {
	Current        int
	Count          int64
	Previous, Next string
}
type LivePage struct {
	CurrentURL string
	identity   admin.Identity
	access     webassets.NavAccess
	// Prefetch is limited to anonymous public documents (ISSUE-075).
	Prefetch bool
	// Share is set only by the social card page (ISSUE-099).
	Share *SharePage
	// Admin is true only for a valid administrator session cookie (ISSUE-109).
	Admin           bool
	AllowEmptyMedia bool
	Page
	Title, Section, Error, DateRange, Timezone string
	Status                                     int
	Stats                                      listening.Stats
	Milestones                                 *milestones.Snapshot
	Awards                                     milestones.Collection
	KPIs                                       []HomeKPI
	PeriodFacts                                *HomePeriodFacts
	HomeRadar                                  HomeRadar
	Cards                                      []Card
	Items                                      []Item
	Comparison                                 *RankComparison
	Listens                                    []ListenView
	Sessions                                   []SessionView // history page only (ISSUE-095)
	// HistoryView and its tabs choose between the list, covers and sessions views (ISSUE-368).
	HistoryView      string
	HistoryTabs      []TrackGroupLink
	Covers           []CoverDay
	SessionList      *SessionList
	Playing          *Item
	Activity         *ActivityGrid
	Errors           map[string]bool
	Pager            Pager
	Options          db.GetItemsOpts
	Params           url.Values
	Periods          []PeriodLink
	TrackGroups      []TrackGroupLink
	Years            []int
	Next             string
	HistoryMore      bool
	WeekStart        int
	Search           string
	MediaActions     []mediaAction
	Media            *MediaPage
	Rewind           *RewindPage
	MetadataDisabled bool
	MetadataGraphs   []MetadataGraph
	MetadataRanking  *MetadataRanking
	// ISSUE-367: the phases page and the link to it from the artists ranking.
	Obsessions    *ObsessionsView
	ObsessionsURL string
	Software      SoftwareDistribution
	Hours         *HourGraph
	// Rediscovery is nil when the Home has nothing to suggest (ISSUE-301).
	Rediscovery *RediscoveryView

	// PlayingToken identifies the shown playback state for live updates (ISSUE-084).
	PlayingToken string

	// homeHidden is the owner's stored list of hidden Home sections (ISSUE-359).
	homeHidden string
}

// Shows reports whether the profile owner keeps a Home section visible, for every viewer (ISSUE-359).
func (p LivePage) Shows(section string) bool {
	return !slices.Contains(strings.Split(p.homeHidden, ","), section)
}

// ManageListening controls listen actions independently of catalog management.
func (p LivePage) ManageListening() bool { return p.access.ManageListening }

func publicProfile(p models.ListeningProfile) Profile {
	v := Profile{RequireLogin: p.RequireLogin, ID: int(p.ID), Slug: p.Slug, Name: p.DisplayName}
	if p.AvatarIcon != nil {
		v.Icon = *p.AvatarIcon
	}
	if p.AvatarColor != nil {
		v.Color = *p.AvatarColor
	}
	if p.AvatarImageID != nil {
		v.Image = *p.AvatarImageID
	}
	return v
}
func itemLinks(slug string, artists []models.SimpleArtist) []Link {
	// Unlinked credits are names only; there is no artist page for ID zero.
	links := make([]Link, 0, len(artists))
	for _, a := range artists {
		url := ""
		if a.ID > 0 {
			url = mediaURL(slug, "artist", a.ID)
		}
		links = append(links, Link{a.Name, url})
	}
	return links
}
func artistItem(slug string, a *models.Artist, rank int64) Item {
	return Item{ID: a.ID, Rank: rank, Count: a.ListenCount, Title: a.Name, URL: mediaURL(slug, "artist", a.ID), Image: a.Image}
}
func albumItem(slug string, a *models.Album, rank int64) Item {
	return Item{ID: a.ID, Rank: rank, Count: a.ListenCount, Title: a.Title, URL: mediaURL(slug, "album", a.ID), Image: a.Image, Artists: itemLinks(slug, a.Artists), Various: a.VariousArtists}
}
func trackItem(slug string, a *models.Track, rank int64) Item {
	return Item{ID: a.ID, Rank: rank, Count: a.ListenCount, Title: a.Title, URL: mediaURL(slug, "track", a.ID), Image: a.Image, Artists: itemLinks(slug, a.Artists)}
}
