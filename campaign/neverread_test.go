package campaign

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// TestUndoneBeforeTheProof asks what becomes of a failover that undoes itself
// within seconds. AWS says that happens on Aurora: it "can promote a reader, report
// it as the writer, and put the original instance back in that role seconds later,
// in which case no failover happened at all" (AuroraTestUtility.java in
// aws-advanced-jdbc-wrapper). Everything server 2 confirmed in those seconds can be
// gone, so this is the run where somebody has to look.
func TestUndoneBeforeTheProof(t *testing.T) {
	t.Parallel()
	for name, proof := range map[string]func(p *pair) func(context.Context) (string, error){
		"nobody saw it": func(p *pair) func(context.Context) (string, error) {
			return func(ctx context.Context) (string, error) {
				for {
					if p.is(func() bool { return p.main == 2 && !p.down }) {
						return "server 2 takes the writes now", nil
					}
					if err := sleep(ctx, 10*time.Second); err != nil {
						return "", err
					}
				}
			}
		},
		"there was an event that said so": func(p *pair) func(context.Context) (string, error) {
			return func(ctx context.Context) (string, error) {
				if err := sleep(ctx, 40*time.Second); err != nil {
					return "", err
				}
				return "", errors.New("Promoting previous primary again")
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPair()
				p.rate = 10 // the run can take 15 minutes
				p.proof = proof(p)
				p.crash = func() {
					atCrash := maps.Clone(p.rows)
					p.failOver(22 * time.Second)
					p.after(27*time.Second, func() { p.undo(atCrash) })
				}
				res, recs, took := p.run(t.Context(), t)
				if gone := p.gone(); gone > 0 && !slices.ContainsFunc(recs, func(r core.Record) bool { return r.E == core.EvRead }) {
					t.Errorf("%d confirmed writes are gone, but after %s the run is %s (%s) and never read anything back", gone, took, res.Outcome, res.Reason)
				}
			})
		})
	}
}

// TestStuckRunIsNeverRead has a database that lost its newest writes in the
// failover and then drops every connection again and again, so it never settles.
// It answers nearly all the time, so reading it back would have worked.
func TestStuckRunIsNeverRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newPair()
		p.rate = 10 // the run takes 15 minutes
		p.crash = func() {
			behind := maps.Clone(p.rows)
			for _, key := range slices.Sorted(maps.Keys(behind))[:5] {
				delete(behind, key)
			}
			p.failOver(28 * time.Second)
			p.after(28*time.Second, func() { p.rows = behind })
			for at := 40 * time.Second; at < 20*time.Minute; at += 20 * time.Second {
				p.after(at, func() { p.life++ })
			}
		}
		res, recs, took := p.run(t.Context(), t)
		if gone := p.gone(); gone > 0 && !slices.ContainsFunc(recs, func(r core.Record) bool { return r.E == core.EvRead }) {
			t.Errorf("%d confirmed writes are gone, but after %s the run is %s (%s) and never read anything back", gone, took, res.Outcome, res.Reason)
		}
	})
}

// TestStuckRunIsReadBack has a database that comes out of the crash without some of
// its writes and never takes another one, but still answers reads. A stuck run says
// nothing about lost writes, so how many are missing has to be reported.
func TestStuckRunIsReadBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := newPair()
		p.crash = func() {
			for _, key := range slices.Sorted(maps.Keys(p.rows))[:5] {
				delete(p.rows, key)
			}
			rows := maps.Clone(p.rows)
			p.down = true
			p.answer = func(context.Context) (map[string]string, error) { return rows, nil }
		}
		res, _, _ := p.run(t.Context(), t)
		if gone := p.gone(); res.Outcome != core.Stuck || gone == 0 || res.Missing != gone {
			t.Errorf("%d confirmed writes are gone, but the run is %s (%s) and says that %d are missing", gone, res.Outcome, res.Reason, res.Missing)
		}
	})
}
