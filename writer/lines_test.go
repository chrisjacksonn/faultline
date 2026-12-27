package writer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// text writes one writer's lines the short way, such as "20ms send k1 n2".
func text(recs []core.Record) string {
	var b strings.Builder
	for _, r := range recs {
		fmt.Fprintf(&b, "%s %s", time.Duration(r.T), r.E)
		if r.N > 0 {
			fmt.Fprintf(&b, " k%d n%d", r.K, r.N)
		}
		if r.Err != "" {
			fmt.Fprintf(&b, " (%s)", r.Err)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// healthy is the first 160ms of every test below: a write every 20ms that takes
// 1ms, 5 to a key.
const healthy = `0s send k1 n1
1ms ok k1 n1
20ms send k1 n2
21ms ok k1 n2
40ms send k1 n3
41ms ok k1 n3
60ms send k1 n4
61ms ok k1 n4
80ms send k1 n5
81ms ok k1 n5
100ms send k2 n6
101ms ok k2 n6
120ms send k2 n7
121ms ok k2 n7
140ms send k2 n8
141ms ok k2 n8
`

func TestLines(t *testing.T) {
	// Each case says what happens to the 9th write, sent at 160ms, and to the
	// attempts to connect that come after it.
	for _, c := range []struct {
		name  string
		write func(ctx context.Context) error
		away  time.Duration // how long connections are refused after that
		stop  time.Duration
		want  string
	}{
		{
			name:  "clean run",
			write: func(context.Context) error { time.Sleep(time.Millisecond); return nil },
			stop:  185 * time.Millisecond,
			want: `160ms send k2 n9
161ms ok k2 n9
180ms send k2 n10
181ms ok k2 n10
`,
		},
		{
			name: "dropped connection",
			write: func(context.Context) error {
				time.Sleep(time.Millisecond)
				return errors.New("connection reset")
			},
			stop: 185 * time.Millisecond,
			want: `160ms send k2 n9
161ms unknown k2 n9 (connection reset)
180ms send k3 n10
181ms ok k3 n10
`,
		},
		{
			name:  "connection that hangs",
			write: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
			stop:  1185 * time.Millisecond,
			want: `160ms send k2 n9
1.16s unknown k2 n9 (context deadline exceeded)
1.16s send k3 n10
1.161s ok k3 n10
1.18s send k3 n11
1.181s ok k3 n11
`,
		},
		{
			name: "database away for half a second",
			write: func(context.Context) error {
				time.Sleep(time.Millisecond)
				return errors.New("connection reset")
			},
			away: 500 * time.Millisecond,
			stop: 665 * time.Millisecond,
			// The attempts are at 161ms, 261ms and so on. The sixth one is
			// the first after the database is back.
			want: `160ms send k2 n9
161ms unknown k2 n9 (connection reset)
161ms note (connection refused)
661ms send k3 n10
662ms ok k3 n10
`,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// The writer moves on while a hung write is still going, so
				// what the two share needs a lock.
				var (
					mu     sync.Mutex
					backAt time.Time
					writes int
				)
				db := &scripted{
					open: func(context.Context) error {
						mu.Lock()
						defer mu.Unlock()
						if time.Now().Before(backAt) {
							return errors.New("connection refused")
						}
						return nil
					},
					write: func(ctx context.Context, _ string) error {
						mu.Lock()
						writes++
						ninth := writes == 9
						if ninth {
							backAt = time.Now().Add(c.away)
						}
						mu.Unlock()
						if ninth {
							return c.write(ctx)
						}
						time.Sleep(time.Millisecond)
						return nil
					},
				}
				log := &memLog{}
				g := start(t, 1, db, log)
				time.Sleep(c.stop)
				g.Stop()
				if got, want := text(log.lines()), healthy+c.want; got != want {
					t.Errorf("got:\n%swant:\n%s", got, want)
				}
			})
		})
	}
}

// TestStopFinishesTheWrite stops a writer in the middle of a write. The answer
// still has to make it into the log.
func TestStopFinishesTheWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := &scripted{write: func(context.Context, string) error {
			time.Sleep(300 * time.Millisecond)
			return nil
		}}
		log := &memLog{}
		g := start(t, 1, db, log)
		time.Sleep(100 * time.Millisecond)
		g.Stop()
		want := "0s send k1 n1\n300ms ok k1 n1\n"
		if got := text(log.lines()); got != want {
			t.Errorf("got:\n%swant:\n%s", got, want)
		}
		if n := db.openConns(); n != 0 {
			t.Errorf("%d connections are still open", n)
		}
	})
}
