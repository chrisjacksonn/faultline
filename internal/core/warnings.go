package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// warnings looks for what makes two databases hard to compare. The go or stop test
// itself only knows medians and lost writes.
func warnings(sides [2][]Result, d Decision) (out []string) {
	warn := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }
	all := slices.Concat(sides[0], sides[1])

	var measured []Result // the runs behind the two medians
	for _, r := range all {
		if len(failovers([]Result{r})) > 0 {
			measured = append(measured, r)
		}
	}
	if d.Runs[0] > 0 && d.Runs[1] > 0 {
		if !SameSettings(measured) {
			warn("The failovers didn't all use the same settings, so their downtimes can't be compared.")
		}
		// If only a lost write made it GO, the downtimes didn't decide anything.
		if far := farApart(failovers(sides[0]), failovers(sides[1])); far == d.Go {
			// A server that refuses connections is noticed at once, and a silent one
			// only when the first write times out. So a median this short can really be
			// close to zero. Being shorter changes a STOP if it's the lower one, and a
			// GO if it's the higher one.
			s, median := measured[0].Run.Settings, min(d.Medians[0], d.Medians[1])
			if far {
				median = max(d.Medians[0], d.Medians[1])
			}
			if blur := s.WriteTimeout + 2*s.RetryPause; median < int64(blur) {
				warn("A median under %s can come from how a server fails instead of how long it was down, and here that could change the answer.", blur)
			}
			for _, other := range otherAnswers(sides) {
				warn("The downtimes give another answer for %s alone.", other)
			}
		}
		if ways := finds(measured); ways != nil {
			warn("Writers find the new server in different ways, which is part of the downtime: %s.", strings.Join(ways, "; "))
		}
	}

	var lossy, unclear, untouched []string
	for _, r := range all {
		switch {
		case r.Outcome != Valid && r.Missing > 0:
			unclear = append(unclear, r.Run.ID)
		case r.Judged == nil:
		case r.Judged.Lost > 0 && r.Run.Info.Promise.Source != "" && !r.Run.Info.Promise.Kept:
			lossy = append(lossy, r.Run.ID)
		}
		if r.Judged != nil && r.Judged.Untouched > 0 {
			untouched = append(untouched, r.Run.ID)
		}
	}
	if len(lossy) > 0 {
		warn("AWS doesn't promise to keep confirmed writes on the setup that lost some in %s.", some(lossy))
	}
	if len(unclear) > 0 {
		warn("Confirmed writes are missing in runs that nobody could judge, so look at their logs: %s.", some(unclear))
	}
	if len(untouched) > 0 {
		warn("Some writers never noticed the crash in %s.", some(untouched))
	}
	return out
}

// otherAnswers lists the pairs of setups whose downtimes alone say something else
// than all of them together, for when one side has more than one setup.
func otherAnswers(sides [2][]Result) (pairs []string) {
	setups := [2]map[string][]Result{{}, {}}
	for i, results := range sides {
		for _, r := range results {
			name := r.Run.Target + "/" + r.Run.Setup
			setups[i][name] = append(setups[i][name], r)
		}
	}
	together := farApart(failovers(sides[0]), failovers(sides[1]))
	for _, a := range slices.Sorted(maps.Keys(setups[0])) {
		for _, b := range slices.Sorted(maps.Keys(setups[1])) {
			x, y := failovers(setups[0][a]), failovers(setups[1][b])
			if len(x) > 0 && len(y) > 0 && farApart(x, y) != together {
				pairs = append(pairs, a+" and "+b)
			}
		}
	}
	return pairs
}

// finds says how the writers of each target found the new server, unless they all
// did it in the same way.
func finds(results []Result) []string {
	ways, targets := map[string]bool{}, map[string]bool{}
	for _, r := range results {
		ways[r.Run.Info.Finds] = true
		targets[r.Run.Target+" "+r.Run.Info.Finds] = true
	}
	if len(ways) < 2 {
		return nil
	}
	return slices.Sorted(maps.Keys(targets))
}

// some names the first few runs of a list.
func some(ids []string) string {
	const most = 5
	if len(ids) <= most {
		return strings.Join(ids, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(ids[:most], ", "), len(ids)-most)
}

// SameSettings says whether every run behind a downtime wrote, waited and gave up in
// the same way. Otherwise their downtimes can't be compared. An invalid run has none,
// so it doesn't matter here.
func SameSettings(results []Result) bool {
	settings := map[Settings]bool{}
	for _, r := range results {
		if r.Outcome != Invalid {
			settings[r.Run.Settings] = true
		}
	}
	return len(settings) <= 1
}
