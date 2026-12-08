package tui

import (
	"cmp"
	"math"
	"slices"
	"unicode"

	"github.com/sahilm/fuzzy"
)

// rankItems returns the indices of items matching query, best match first. An
// empty query keeps the original order. Every item — the fixed /commands and
// the sessions alike — is fuzzy-matched on its text, so typing a few characters
// in any order narrows the list the same way everywhere: "ns" surfaces
// /new-session, "ds" surfaces /detach-session. The matcher favors a letter that
// starts a word, and both "/" and "-" count as word boundaries to it, so each
// word of a command is easy to reach: "h" finds /help ahead of /clear-history.
//
// In every list, recently used items go first, as in VS Code's quick picks,
// most recent first (see pickerItem.recent) — and in the main menu, sessions
// before commands. With no query that is within each group, so the sessions
// stay on top; with one, only those it matches from the start of a word go
// first — a fuzzy match can pick its letters from anywhere, and "h" should
// still find /help ahead of a recently used /share-namespace.
func rankItems(items []pickerItem, query string) []int {
	if query == "" {
		idx := make([]int, len(items))
		for i := range idx {
			idx[i] = i
		}

		// The main menu, the one list with commands, lists its sessions before
		// them: sorting by group keeps them so.
		slices.SortStableFunc(idx, func(a, b int) int {
			return cmp.Or(byPinned(items[a], items[b]), byGroup(items[a], items[b]), byRecent(items[a], items[b]))
		})

		return idx
	}

	texts := make([]string, len(items))
	for i, it := range items {
		texts[i] = it.matchText()
	}

	var lifted, rest []int

	for _, m := range fuzzy.Find(query, texts) {
		if items[m.Index].recent > 0 && matchesWord(texts[m.Index], query) {
			lifted = append(lifted, m.Index)
		} else {
			rest = append(rest, m.Index)
		}
	}

	slices.SortStableFunc(lifted, func(a, b int) int {
		return cmp.Or(byGroup(items[a], items[b]), byRecent(items[a], items[b]))
	})

	return append(lifted, rest...)
}

// byPinned orders a pinned item first (see pickerItem.pinned).
func byPinned(a, b pickerItem) int {
	switch {
	case a.pinned == b.pinned:
		return 0
	case a.pinned:
		return -1
	default:
		return 1
	}
}

// byGroup orders sessions before commands.
func byGroup(a, b pickerItem) int {
	switch {
	case a.isCmd == b.isCmd:
		return 0
	case b.isCmd:
		return -1
	default:
		return 1
	}
}

// byRecent orders the more recently used item first, and any recent one before
// the rest.
func byRecent(a, b pickerItem) int {
	rank := func(it pickerItem) int {
		if it.recent > 0 {
			return it.recent
		}

		return math.MaxInt
	}

	return cmp.Compare(rank(a), rank(b))
}

// matchesWord reports whether query's letters appear in order in text from the
// start of one of its words, ignoring case: "hi" in "/clear-history", but not
// "h" in "/share-namespace".
func matchesWord(text, query string) bool {
	t, q := []rune(text), []rune(query)

	for i := range t {
		startsWord := i == 0 || !isWordRune(t[i-1])
		if startsWord && isSubsequence(q, t[i:]) {
			return true
		}
	}

	return false
}

// isSubsequence reports whether q's runes appear in t in order, ignoring case,
// the first of them at t's start.
func isSubsequence(q, t []rune) bool {
	if len(q) == 0 || len(t) == 0 || unicode.ToLower(q[0]) != unicode.ToLower(t[0]) {
		return false
	}

	j := 0

	for _, r := range t {
		if j < len(q) && unicode.ToLower(r) == unicode.ToLower(q[j]) {
			j++
		}
	}

	return j == len(q)
}
