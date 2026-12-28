package ingest

import (
	"regexp"
	"strings"
)

var (
	// Bracketed feat patterns
	bracketFeatPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\([fF]eat\. ([^)]*)\)`),
		regexp.MustCompile(`(?i)\[[fF]eat\. ([^\]]*)\]`),
	}
	// Inline feat (not in brackets)
	inlineFeatPattern = regexp.MustCompile(`(?i)[fF]eat\. ([^()\[\]]+)$`)

	// Delimiters only used inside feat. sections. "and" counts only as a separate word, so
	// "Timbaland" stays whole, and a mark followed by "and" is a single separator, as in
	// "A, B, and C" (#70). \p{Z} adds the Unicode spaces that \s leaves out.
	featSplitDelimiters = regexp.MustCompile(`(?i)[\s\p{Z}]*[,&·](?:[\s\p{Z}]*and[\s\p{Z}]+|[\s\p{Z}]*)|[\s\p{Z}]+and[\s\p{Z}]+`)
)

// FeaturedArtistLookup finds exact, eligible artist aliases in one catalog read.
type FeaturedArtistLookup func([]string) (map[string]bool, error)

// ParseArtists extracts text credits when no catalog lookup is available.
func ParseArtists(artist, title string, separators []*regexp.Regexp) []string {
	lead, artistFeatures := extractFeatures(artist, true)
	_, titleFeatures := extractFeatures(title, false)
	return joinArtistCredits(lead, artistFeatures, titleFeatures, separators, nil)
}

// ParseFeaturedArtists parses text only when a feat. section is present. Callers
// keep their usual handling of plain credits when it returns nil.
func ParseFeaturedArtists(artist, title string, separators []*regexp.Regexp, lookup FeaturedArtistLookup) ([]string, error) {
	lead, artistFeatures := extractFeatures(artist, true)
	_, titleFeatures := extractFeatures(title, false)
	if len(artistFeatures)+len(titleFeatures) == 0 {
		return nil, nil
	}
	var candidates []string
	for _, sections := range [][]featureSection{artistFeatures, titleFeatures} {
		for _, section := range sections {
			if len(section.cuts) == 0 {
				continue
			}
			candidates = append(candidates, section.span(0, len(section.cuts)))
			// Try the full section regardless of length. Limit substring probes
			// to lists of at most eight parts (27 proper multi-part spans).
			if len(section.cuts) >= maxFeaturedParts {
				continue
			}
			for first := 0; first < len(section.cuts); first++ {
				for last := first + 1; last <= len(section.cuts); last++ {
					if first != 0 || last != len(section.cuts) {
						candidates = append(candidates, section.span(first, last))
					}
				}
			}
		}
	}
	var known map[string]bool
	if len(candidates) > 0 {
		var err error
		known, err = lookup(candidates)
		if err != nil {
			return nil, err
		}
	}
	return joinArtistCredits(lead, artistFeatures, titleFeatures, separators, known), nil
}

const maxFeaturedParts = 8

type featureSection struct {
	text string
	cuts [][]int
}

// extractFeatures keeps the bracketed and inline forms and their existing order.
func extractFeatures(text string, stripBrackets bool) (string, []featureSection) {
	var sections []featureSection
	for _, pattern := range bracketFeatPatterns {
		if matches := pattern.FindStringSubmatch(text); matches != nil {
			if stripBrackets {
				text = strings.Replace(text, matches[0], "", 1)
			}
			sections = append(sections, newFeatureSection(matches[1]))
		}
	}
	if matches := inlineFeatPattern.FindStringSubmatch(text); matches != nil {
		text = strings.Replace(text, matches[0], "", 1)
		sections = append(sections, newFeatureSection(matches[1]))
	}
	return text, sections
}

// newFeatureSection keeps offsets so a candidate retains punctuation and spaces.
func newFeatureSection(text string) featureSection {
	return featureSection{text: text, cuts: featSplitDelimiters.FindAllStringIndex(text, -1)}
}

// span returns the original spelling of a contiguous range of parts.
func (s featureSection) span(first, last int) string {
	start, end := 0, len(s.text)
	if first > 0 {
		start = s.cuts[first-1][1]
	}
	if last < len(s.cuts) {
		end = s.cuts[last][0]
	}
	return strings.TrimSpace(s.text[start:end])
}

// addNames takes the whole known credit first, then the longest known span
// starting at each remaining part. Unknown parts use the original delimiters.
func (s featureSection) addNames(known map[string]bool, add func(string)) {
	whole := s.span(0, len(s.cuts))
	if known[whole] {
		add(whole)
		return
	}
	for first := 0; first <= len(s.cuts); {
		last := first
		if len(known) > 0 && len(s.cuts) < maxFeaturedParts {
			for end := len(s.cuts); end > first; end-- {
				if known[s.span(first, end)] {
					last = end
					break
				}
			}
		}
		add(s.span(first, last))
		first = last + 1
	}
}

// joinArtistCredits preserves the parser's ordering and de-duplicates names.
func joinArtistCredits(lead string, artistFeatures, titleFeatures []featureSection, separators []*regexp.Regexp, known map[string]bool) []string {
	var out []string
	seen := make(map[string]bool)
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	for _, section := range artistFeatures {
		section.addNames(known, add)
	}
	before := len(out)
	for _, re := range separators {
		for _, name := range re.Split(lead, -1) {
			if name != lead {
				add(name)
			}
		}
	}
	if len(out) == before {
		add(lead)
	}
	for _, section := range titleFeatures {
		section.addNames(known, add)
	}
	return out
}
