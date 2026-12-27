package cleanup

// The rules for when something may be deleted. There's no AWS in this file, so
// that they can be tested hard.

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// maxAhead is the furthest away a deadline can honestly be. Everything that
// sets one sets it a few hours ahead, so a later one is a typo or a bug.
const maxAhead = 24 * time.Hour

// cleanupStack is the stack of the cleanup Lambda itself. It's never touched.
const cleanupStack = "cleanup"

// stack is everything that shares one stack tag.
type stack struct {
	name      string
	resources []resource
	deadline  time.Time // the latest delete-after on anything in it, zero if nothing has one
	mistake   string    // why the whole stack has to be left alone, "" if it's fine
}

// expired says that the stack may be deleted.
func (s stack) expired(now time.Time) bool {
	return s.mistake == "" && !s.deadline.IsZero() && now.After(s.deadline)
}

// deletable is what may be deleted now. A thing without a deadline of its own
// is never deleted, even in a stack whose time is up.
func (s stack) deletable(now time.Time) []resource {
	if !s.expired(now) {
		return nil
	}
	var out []resource
	for _, r := range s.resources {
		if _, ok := r.tags[core.TagDeleteAfter]; ok {
			out = append(out, r)
		}
	}
	return out
}

// group sorts resources into stacks, ordered by name. Anything that isn't
// Faultline's, has no stack or belongs to the cleanup stack is left out, so
// nothing later on can delete it.
func group(resources []resource, now time.Time) []stack {
	byName := map[string][]resource{}
	for _, r := range resources {
		name := r.tags[core.TagStack]
		if r.tags[core.TagProject] != core.ProjectName || name == "" || name == cleanupStack {
			continue
		}
		byName[name] = append(byName[name], r)
	}
	var stacks []stack
	for name, rs := range byName {
		s := stack{name: name, resources: rs}
		s.deadline, s.mistake = latestDeadline(rs, now)
		stacks = append(stacks, s)
	}
	slices.SortFunc(stacks, func(a, b stack) int { return strings.Compare(a.name, b.name) })
	return stacks
}

// latestDeadline takes the latest one, so that a stack whose tags were only
// half moved isn't deleted early. One deadline that makes no sense is enough to
// leave the whole stack alone, because it might have been the latest.
func latestDeadline(resources []resource, now time.Time) (latest time.Time, mistake string) {
	for _, r := range resources {
		value, ok := r.tags[core.TagDeleteAfter]
		if !ok {
			continue
		}
		t, err := time.Parse(time.RFC3339, value)
		switch {
		case err != nil:
			return time.Time{}, fmt.Sprintf("%s has a %s that can't be read: %q", r, core.TagDeleteAfter, value)
		case t.After(now.Add(maxAhead)):
			return time.Time{}, fmt.Sprintf("%s has a %s more than a day away: %s", r, core.TagDeleteAfter, value)
		}
		if t.After(latest) {
			latest = t
		}
	}
	return latest, ""
}
