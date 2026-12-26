// Package delivery recognizes worker bootstrap messages without reading task bodies.
package delivery

import (
	"regexp"
	"strings"
)

var (
	titleLine = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9 .,+&()_:/#-]{0,71}$")
	marker    = regexp.MustCompile("^Agenta delivery ([A-Za-z0-9]+)\\.")
)

// ValidTitle limits the public, single-line English summary to display-safe text.
func ValidTitle(title string) bool {
	return titleLine.MatchString(title) && strings.ContainsAny(title, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
}

// Parse accepts both titled assignments and original delivery-only prompts.
func Parse(prompt string) (id, title string) {
	title, body, ok := strings.Cut(prompt, "\n")
	if ok && ValidTitle(title) {
		if match := marker.FindStringSubmatch(body); match != nil {
			return match[1], title
		}
	}
	if match := marker.FindStringSubmatch(prompt); match != nil {
		return match[1], ""
	}
	return "", ""
}
