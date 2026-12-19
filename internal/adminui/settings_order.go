package adminui

import (
	"sort"
	"strconv"
	"strings"

	"github.com/ebrgr/tunetrail/internal/adminweb"
	"github.com/ebrgr/tunetrail/internal/i18n"
	"github.com/ebrgr/tunetrail/internal/settings"
)

var sourceNames = []string{"navidrome", "musicbrainz", "listenbrainz"}
var sourceOrders = []string{
	"navidrome,musicbrainz,listenbrainz", "navidrome,listenbrainz,musicbrainz",
	"musicbrainz,navidrome,listenbrainz", "musicbrainz,listenbrainz,navidrome",
	"listenbrainz,navidrome,musicbrainz", "listenbrainz,musicbrainz,navidrome",
}

// sourcePriorityKey retains the existing configuration identifiers behind the composite control.
func sourcePriorityKey(source string) string {
	return "TUNETRAIL_ENRICHMENT_" + strings.ToUpper(source) + "_PRIORITY"
}

// isSourcePriority limits composite edits to the three known providers.
func isSourcePriority(name string) bool {
	for _, source := range sourceNames {
		if name == sourcePriorityKey(source) {
			return true
		}
	}
	return false
}

// orderedSources uses the engine's priority/id ordering, including existing ties.
func orderedSources(values map[string]string) (string, bool) {
	sources := append([]string(nil), sourceNames...)
	priorities := map[string]int{}
	tied := false
	seen := map[int]bool{}
	for _, source := range sources {
		n, err := strconv.Atoi(values[sourcePriorityKey(source)])
		if err != nil {
			n = 0
		} // Unavailable snapshots have no values; saving still requires a valid revision.
		priorities[source] = n
		tied = tied || seen[n]
		seen[n] = true
	}
	sort.Slice(sources, func(i, j int) bool {
		if priorities[sources[i]] != priorities[sources[j]] {
			return priorities[sources[i]] < priorities[sources[j]]
		}
		return sources[i] < sources[j] // "navidrome-subsonic" has the same relative ID order.
	})
	return strings.Join(sources, ","), tied
}

// sourceOrderLocked treats priorities as one setting when any member has an override.
func sourceOrderLocked(snap settings.SettingsSnapshot) bool {
	for _, source := range sourceNames {
		origin := snap.Origins[sourcePriorityKey(source)]
		if origin == settings.OriginEnvironment || origin == settings.OriginFile {
			return true
		}
	}
	return false
}

// sourceOrderField preserves invalid drafts instead of silently selecting a valid sequence.
func sourceOrderField(snap settings.SettingsSnapshot, draft map[string]string, locale *i18n.View) (settingField, bool) {
	values := snap.Saved
	locked := sourceOrderLocked(snap)
	if locked {
		values = snap.Effective
	}
	value, tied := orderedSources(values)
	if submitted, ok := draft["source_order"]; ok && !locked {
		value = submitted
	}
	field := settingField{Name: "source_order", Label: adminText(locale, "admin.settings.order", "Execution order"), Description: adminText(locale, "admin.settings.order_help", "First to last. Disabled sources keep their position and are skipped."), Value: value, Overridden: locked}
	for _, order := range sourceOrders {
		label := strings.NewReplacer("navidrome", "Navidrome", "musicbrainz", "MusicBrainz", "listenbrainz", "ListenBrainz", ",", " → ").Replace(order)
		field.Options = append(field.Options, settingOption{order, label, order == value})
	}
	valid := false
	for _, option := range field.Options {
		valid = valid || option.Selected
	}
	if !valid {
		field.Options = append([]settingOption{{value, adminText(locale, "admin.invalid_option", "Invalid: {{.Value}}", "Value", value), true}}, field.Options...)
	}
	return field, tied
}

// prepareSourceOrder validates before any write or probe and preserves unchanged numeric priorities.
func prepareSourceOrder(form *adminweb.PreparedForm, snap settings.SettingsSnapshot, draft map[string]string) bool {
	values, present := form.Values["source_order"]
	if sourceOrderLocked(snap) {
		return !present
	}
	if !present || len(values) != 1 {
		return false
	}
	valid := false
	for _, order := range sourceOrders {
		valid = valid || order == values[0]
	}
	if !valid {
		return false
	}
	current, _ := orderedSources(snap.Saved)
	if values[0] != current {
		for i, source := range strings.Split(values[0], ",") {
			draft[sourcePriorityKey(source)] = strconv.Itoa((i + 1) * 100)
		}
	}
	return true
}
