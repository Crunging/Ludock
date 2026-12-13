// Package views holds Ludock's templ pages and fragments.
package views

import (
	"net/url"
	"strconv"
)

// Asset maps an asset name to its versioned URL; set by the web package.
var Asset = func(name string) string { return "/assets/" + name }

func urlQuery(value string) string { return url.QueryEscape(value) }

func bindingValues(revision int64) string {
	return `{"bindingRevision":"` + int64Text(revision) + `"}`
}

func intText(value int) string { return strconv.Itoa(value) }

func int64Text(value int64) string { return strconv.FormatInt(value, 10) }

func ItemCount(count int) string {
	if count == 1 {
		return "1 item"
	}
	return intText(count) + " items"
}
