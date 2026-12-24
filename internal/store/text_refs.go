package store

import (
	"regexp"
	"strconv"
)

// namedTaskRE finds a task named as "hk <id>" in free text, in any case. A
// requester points at the task holding the full package this way, and the
// files on that task are what the request means its reader to open.
var namedTaskRE = regexp.MustCompile(`(?i)\bhk\s+([0-9]+)`)

// NamedTaskIDs returns up to max task ids the texts name as "hk <id>", reading
// the texts in the order given, distinct, and never self. A name never spans
// two texts.
func NamedTaskIDs(self int64, max int, texts ...string) []int64 {
	seen := map[int64]bool{self: true}
	ids := make([]int64, 0, max)
	for _, text := range texts {
		for _, match := range namedTaskRE.FindAllStringSubmatch(text, -1) {
			id, err := strconv.ParseInt(match[1], 10, 64)
			if err != nil || id < 1 || seen[id] {
				continue
			}
			seen[id] = true
			ids = append(ids, id)
			if len(ids) == max {
				return ids
			}
		}
	}
	return ids
}

// citedSHARE finds a content address written in free text. The word boundaries
// keep a longer hex run from yielding a 64-digit piece of itself.
var citedSHARE = regexp.MustCompile(`\b[0-9a-f]{64}\b`)

// citedSHAs returns up to max distinct content addresses the text cites, in
// text order, and whether it cites more.
func citedSHAs(text string, max int) (shas []string, more bool) {
	seen := map[string]bool{}
	for _, sha := range citedSHARE.FindAllString(text, -1) {
		if seen[sha] {
			continue
		}
		if len(shas) == max {
			return shas, true
		}
		seen[sha] = true
		shas = append(shas, sha)
	}
	return shas, false
}
