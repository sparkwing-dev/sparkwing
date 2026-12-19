package main

import "strings"

// trackedSourceBranch reverses origin's fetch mappings. A tag, custom ref, or
// tracking ref that could have come from different sources identifies no branch.
func trackedSourceBranch(tracking string, refspecs []string) string {
	var selected string
	for _, spec := range refspecs {
		from, to, mapped := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
		match, ok := refspecMatch(to, tracking)
		if !mapped || !ok {
			continue
		}
		candidate := strings.Replace(from, "*", match, 1)
		if excludedFetchRef(candidate, refspecs) {
			continue
		}
		branch, ok := strings.CutPrefix(candidate, "refs/heads/")
		if !ok || branch == "" || selected != "" && selected != branch {
			return ""
		}
		selected = branch
	}
	return selected
}

func excludedFetchRef(source string, refspecs []string) bool {
	for _, spec := range refspecs {
		if exclude, negative := strings.CutPrefix(spec, "^"); negative {
			if _, matches := refspecMatch(exclude, source); matches {
				return true
			}
		}
	}
	return false
}

func refspecMatch(pattern, ref string) (string, bool) {
	before, after, wildcard := strings.Cut(pattern, "*")
	if !wildcard {
		return "", pattern == ref
	}
	match, ok := strings.CutPrefix(ref, before)
	if !ok {
		return "", false
	}
	return strings.CutSuffix(match, after)
}
