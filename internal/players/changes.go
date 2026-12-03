package players

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Crunging/Ludock/internal/games"
)

func changeMessage(before, after *Reading) string {
	if before == nil || before.Failed || after.Failed || before.ambiguousTime || after.ambiguousTime ||
		before.ContainerID == "" || before.ContainerID != after.ContainerID || before.StartedAt <= 0 || before.StartedAt != after.StartedAt {
		return ""
	}
	oldNames, oldComplete := completeNames(before)
	newNames, newComplete := completeNames(after)
	// Status names are account names. A console plugin may list nicknames.
	comparable := before.Via == after.Via || before.Online == 0 || after.Online == 0 ||
		(before.Via == ViaConsole && slices.Equal(before.Names, before.IDs)) ||
		(after.Via == ViaConsole && slices.Equal(after.Names, after.IDs))
	if comparable && oldComplete && newComplete {
		oldKeys, newKeys := oldNames, newNames
		if before.Via == ViaConsole && after.Via == ViaConsole && len(before.IDs) == len(oldNames) && len(after.IDs) == len(newNames) &&
			!slices.Contains(before.IDs, "") && !slices.Contains(after.IDs, "") {
			oldKeys, newKeys = before.IDs, after.IDs
		}
		changes := describeChange(newNames, newKeys, oldKeys, "joined") + describeChange(oldNames, oldKeys, newKeys, "left")
		if changes == "" {
			return ""
		}
		online := fmt.Sprintf("%d online.", after.Online)
		if after.Online == 0 {
			online = "Nobody online."
		}
		return changes + online
	}
	if before.Online == after.Online {
		return ""
	}
	direction := "up"
	if after.Online < before.Online {
		direction = "down"
	}
	return fmt.Sprintf("%d online, %s from %d.", after.Online, direction, before.Online)
}

func describeChange(names, keys, previous []string, verb string) string {
	var changed []string
	for i, key := range keys {
		if !slices.Contains(previous, key) {
			changed = append(changed, names[i])
		}
	}
	var who string
	switch len(changed) {
	case 0:
		return ""
	case 1, 2:
		who = strings.Join(changed, " and ")
	case 3:
		who = changed[0] + ", " + changed[1] + " and " + changed[2]
	default:
		who = fmt.Sprintf("%s, %s and %d others", changed[0], changed[1], len(changed)-2)
	}
	return who + " " + verb + ". "
}

func completeNames(r *Reading) ([]string, bool) {
	names := r.queryNames
	if r.Via == ViaConsole {
		names = r.Names
		if r.listed != nil && !slices.Equal(*r.listed, names) {
			return nil, false
		}
	}
	if len(names) != r.Online {
		return nil, false
	}
	seen := map[string]bool{}
	for _, name := range names {
		if name == "" || seen[name] || utf8.RuneCountInString(name) >= games.MaxNameRunes || strings.Contains(name, "[redacted]") ||
			strings.ContainsFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return nil, false
		}
		seen[name] = true
	}
	return names, true
}
