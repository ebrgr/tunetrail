package webassets

import (
	"regexp"
	"strings"
)

const newsVersionLimit = 10
const newsCharacterLimit = 20000

var newsHeading = regexp.MustCompile(`(?m)^## \[([^\]\r\n]+)\]`)

type NewsVersion struct {
	Version string
	Visible bool
}

type NewsEntry struct {
	Version   string
	Text      string
	Truncated bool
}

type News struct {
	Current  string
	Versions []NewsVersion
	Entries  []NewsEntry
}

// releaseNews selects exact source slices in changelog order, across both numbering schemes.
// Only the final character limit can cut a section; Markdown and references remain untouched.
func releaseNews(source, current string) News {
	news := News{Current: current}
	headings := newsHeading.FindAllStringSubmatchIndex(source, -1)
	started := false
	remaining := newsCharacterLimit
	for i, heading := range headings {
		name := source[heading[2]:heading[3]]
		if name == "Unreleased" {
			continue
		}
		if name == current {
			started = true
		}
		if !started {
			continue
		}
		end := len(source)
		if i+1 < len(headings) {
			end = headings[i+1][0]
		}
		text := source[heading[0]:end]
		visible := false
		for line := range strings.SplitSeq(text, "\n") {
			if strings.HasPrefix(line, "- ") && !strings.Contains(line, "No user-visible changes") {
				visible = true
				break
			}
		}
		news.Versions = append(news.Versions, NewsVersion{Version: name, Visible: visible})
		if !visible || len(news.Entries) == newsVersionLimit || remaining == 0 {
			continue
		}
		characters := []rune(text)
		truncated := len(characters) > remaining
		if truncated {
			characters = characters[:remaining]
			text = string(characters)
		}
		remaining -= len(characters)
		news.Entries = append(news.Entries, NewsEntry{Version: name, Text: text, Truncated: truncated})
	}
	return news
}
