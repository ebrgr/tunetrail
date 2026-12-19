package webui

import "github.com/ebrgr/tunetrail/internal/summary"

type RewindChoice struct {
	Label, URL                    string
	Current, Disabled, InProgress bool
}
type RewindItem struct {
	Item
	Minutes int64
}
type RewindGroup struct {
	Title string
	Items []RewindItem
}
type RewindPage struct {
	Title, PeriodLabel          string
	ShareURL                    string // empty when there is nothing to share (ISSUE-099)
	Year, Month                 int
	ShowTime, InProgress, Empty bool
	Stats                       *summary.Summary
	Discoveries                 []RewindDiscovery
	Groups                      []RewindGroup
	Monthly, Yearly             RewindChoice
	PreviousYear, NextYear      RewindChoice
	Years, Months               []RewindChoice
}

// RewindDiscovery presents a category independently, including missing albums and zero novelty.
type RewindDiscovery struct {
	Title       string
	New, Unique int
	Percent     float32
	Leader      *Item
}
