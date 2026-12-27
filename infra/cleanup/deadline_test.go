package cleanup

import (
	"slices"
	"testing"
	"time"
)

var now = time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC)

func at(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }

// thing is a resource of one of our stacks. An empty deadline means that it has
// no delete-after tag.
func thing(id, stack, deadline string) resource {
	r := resource{kind: "ec2:instance", id: id, tags: map[string]string{"project": "faultline", "stack": stack}}
	if deadline != "" {
		r.tags["delete-after"] = deadline
	}
	return r
}

func ids(resources []resource) []string {
	var out []string
	for _, r := range resources {
		out = append(out, r.id)
	}
	return out
}

func TestWhatMayBeDeleted(t *testing.T) {
	foreign := thing("foreign", "aurora", at(-time.Hour))
	foreign.tags["project"] = "someone-elses"
	untagged := thing("untagged", "aurora", at(-time.Hour))
	delete(untagged.tags, "project")
	emptyTag := thing("empty", "aurora", "")
	emptyTag.tags["delete-after"] = ""

	for _, c := range []struct {
		name      string
		resources []resource
		want      []string // what may be deleted
		mistake   bool
	}{
		{name: "time is up", resources: []resource{thing("a", "aurora", at(-grace-time.Second))}, want: []string{"a"}},
		{name: "only just past the deadline", resources: []resource{thing("a", "aurora", at(-grace))}},
		{name: "at the deadline itself", resources: []resource{thing("a", "aurora", at(0))}},
		{name: "time left", resources: []resource{thing("a", "aurora", at(time.Hour))}},
		{name: "another time zone", resources: []resource{thing("a", "aurora", "2027-01-02T16:00:00+02:00")}, want: []string{"a"}},
		{name: "half moved tags keep the whole stack", resources: []resource{
			thing("old", "aurora", at(-time.Hour)), thing("new", "aurora", at(3*time.Hour)),
		}},
		{name: "half moved tags, all past", resources: []resource{
			thing("old", "aurora", at(-2*time.Hour)), thing("new", "aurora", at(-time.Hour)),
		}, want: []string{"old", "new"}},
		{name: "another stack doesn't count", resources: []resource{
			thing("a", "aurora", at(-time.Hour)), thing("m", "mysql", at(time.Hour)),
		}, want: []string{"a"}},
		{name: "no deadline", resources: []resource{thing("a", "aurora", "")}},
		{name: "no deadline next to an expired one", resources: []resource{
			thing("a", "aurora", at(-time.Hour)), thing("b", "aurora", ""),
		}, want: []string{"a"}},
		{name: "not our project", resources: []resource{foreign, untagged}},
		{name: "a foreign deadline doesn't keep our stack", resources: []resource{
			thing("a", "aurora", at(-2*time.Hour)), foreign,
		}, want: []string{"a"}},
		{name: "no stack", resources: []resource{thing("a", "", at(-time.Hour))}, want: []string{"a"}},
		{name: "no stack and no deadline", resources: []resource{thing("a", "", "")}},
		{name: "the cleanup stack", resources: []resource{thing("a", "cleanup", at(-time.Hour))}},
		{name: "unreadable", resources: []resource{thing("a", "aurora", "tomorrow")}, mistake: true},
		{name: "empty", resources: []resource{emptyTag}, mistake: true},
		{name: "a date without a time", resources: []resource{thing("a", "aurora", "2027-01-01")}, mistake: true},
		{name: "one unreadable keeps the stack", resources: []resource{
			thing("a", "aurora", at(-time.Hour)), thing("b", "aurora", "soon"),
		}, mistake: true},
		{name: "a day away is fine", resources: []resource{thing("a", "aurora", at(24*time.Hour))}},
		{name: "more than a day away", resources: []resource{
			thing("a", "aurora", at(-time.Hour)), thing("b", "aurora", at(24*time.Hour+time.Second)),
		}, mistake: true},
	} {
		var got []string
		mistake := false
		for _, s := range group(c.resources, now) {
			got = append(got, ids(s.deletable(now))...)
			mistake = mistake || s.mistake != ""
		}
		if !slices.Equal(got, c.want) || mistake != c.mistake {
			t.Errorf("%s: may delete %v (mistake %v), want %v (mistake %v)", c.name, got, mistake, c.want, c.mistake)
		}
	}
}

// A second stack of one database has almost the same name. Neither may live or go
// because of the other.
func TestStacksWithAlmostTheSameName(t *testing.T) {
	for _, other := range []string{"aurora-2", "aurora2", "Aurora", "aurora ", "auror"} {
		over, running := thing("over", "aurora", at(-time.Hour)), thing("running", other, at(time.Hour))
		for range 2 {
			var got []string
			for _, s := range group([]resource{over, running}, now) {
				got = append(got, ids(s.deletable(now))...)
			}
			if !slices.Equal(got, []string{"over"}) {
				t.Errorf("%q is over and %q isn't, but %q may be deleted", over.tags["stack"], running.tags["stack"], got)
			}
			over.tags["stack"], running.tags["stack"] = running.tags["stack"], over.tags["stack"]
		}
	}
}

// A deadline that's Go's zero time is long past, or a mistake. It can't mean that
// there is none: then the thing stays forever, and nothing says so.
func TestADeadlineInTheYearOne(t *testing.T) {
	for _, s := range group([]resource{thing("a", "aurora", "0001-01-01T00:00:00Z")}, now) {
		if len(s.deletable(now)) == 0 && s.mistake == "" {
			t.Error("neither deleted nor a mistake")
		}
	}
}
