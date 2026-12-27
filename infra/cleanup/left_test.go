package cleanup

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestLeft(t *testing.T) {
	for name, c := range map[string]struct {
		deadlines []time.Duration // of the things in the stack, 0 for one without a deadline
		want      time.Duration
		bad       bool
	}{
		"the latest one counts":     {deadlines: []time.Duration{time.Hour, 3 * time.Hour, 2 * time.Hour}, want: 3 * time.Hour},
		"one thing has no deadline": {deadlines: []time.Duration{0, time.Hour}, want: time.Hour},
		"the time is up":            {deadlines: []time.Duration{-time.Hour}, want: -time.Hour},
		"no deadline at all":        {deadlines: []time.Duration{0}, bad: true},
		"a year away":               {deadlines: []time.Duration{time.Hour, 365 * 24 * time.Hour}, bad: true},
		"nothing there":             {bad: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fake{}
				f.add(arn+"rds:us-east-1:123456789012:db:other", "mysql", from(9*time.Hour))
				for _, d := range c.deadlines {
					thing := f.add(arn+"rds:us-east-1:123456789012:db:one", "aurora", from(d))
					if d == 0 {
						delete(thing.tags, "delete-after")
					}
				}
				l := &lease{clients: f.clients(), stack: "aurora"}
				got, err := l.Left(t.Context())
				if (err != nil) != c.bad || got != c.want {
					t.Errorf("got %s and %v, want %s", got, err, c.want)
				}
			})
		})
	}
}
