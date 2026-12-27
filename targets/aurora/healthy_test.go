package aurora

import (
	"strings"
	"testing"
)

func TestKeepingUp(t *testing.T) {
	writer := replica{name: "aurora-1", writer: true, lag: -1, age: -1}
	reader := replica{name: "aurora-2", lag: 20, age: 1}
	with := func(change func(*replica)) []replica {
		r := reader
		change(&r)
		return []replica{writer, r}
	}
	for name, c := range map[string]struct {
		replicas []replica
		waiting  string // part of the error, or "" for healthy
	}{
		"close behind":         {[]replica{writer, reader}, ""},
		"no reader yet":        {[]replica{writer}, "isn't replicating"},
		"just close enough":    {with(func(r *replica) { r.lag, r.age = 1000, 10 }), ""},
		"just too far behind":  {with(func(r *replica) { r.lag = 1001 }), "1.001s behind"},
		"just too quiet":       {with(func(r *replica) { r.age = 10.6 }), "11s ago"},
		"behind":               {with(func(r *replica) { r.lag = 1500 }), "1.5s behind"},
		"silent":               {with(func(r *replica) { r.age = 300 }), "5m0s ago"},
		"quiet for 50 seconds": {with(func(r *replica) { r.age = 50 }), "50s ago"},
		"no lag reported":      {with(func(r *replica) { r.lag = -1 }), "hasn't reported"},
		"no update time":       {with(func(r *replica) { r.age = -1 }), "hasn't reported"},
		"old writer lingers":   {[]replica{writer, {name: "aurora-2", writer: true}}, "calls itself the writer"},
		"nothing at all":       {nil, "isn't replicating"},
	} {
		t.Run(name, func(t *testing.T) {
			err := keepingUp(c.replicas, "aurora-1", "aurora-2")
			if (err == nil) != (c.waiting == "") || err != nil && !strings.Contains(err.Error(), c.waiting) {
				t.Errorf("got %v, want %q", err, c.waiting)
			}
		})
	}
}
