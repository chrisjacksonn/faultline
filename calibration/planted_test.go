package calibration

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// plant is what a test does to the pretend database. The zero value does
// nothing, which gives an honest database.
type plant struct {
	// forget is asked about every write as it's confirmed. If it says yes, the
	// write is never saved.
	forget func(d *database, id core.Write) bool
	// crash changes what the database holds when it goes down.
	crash func(d *database)
	// read changes what it holds just before the read back with this number.
	read func(d *database, pass int)
}

// database goes down for 2 seconds when it's crashed. It remembers every write it
// confirmed, so a test can say which ones have to be reported.
type database struct {
	run   string
	plant plant

	mu      sync.Mutex
	rows    map[string]string
	said    []core.Write // every write it confirmed, in order
	atCrash int          // how many of them came before the crash
	crashed bool
	old     map[string]string // what it held when it crashed
	up      time.Time         // when it takes connections again
	life    int               // goes up when every connection drops
	passes  int               // how many times everything has been read back
}

const outage = 2 * time.Second

var errDown = errors.New("connection reset by the pretend database")

func (d *database) before() []core.Write { return d.said[:d.atCrash] }
func (d *database) after() []core.Write  { return d.said[d.atCrash:] }

func (d *database) key(w, k int) string { return core.Key(d.run, w, k) }

// hold puts a confirmed write's value in its key.
func (d *database) hold(id core.Write) { d.rows[d.key(id.W, id.K)] = core.Value(d.run, id) }

func (d *database) Describe(context.Context) (core.Info, error) {
	return core.Info{Engine: "database with a planted bug"}, nil
}

func (d *database) SetUp(context.Context) error { return nil }
func (d *database) Close() error                { return nil }

func (d *database) Healthy(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if time.Now().Before(d.up) {
		return errDown
	}
	return nil
}

func (d *database) Open(ctx context.Context) (core.Session, error) {
	if err := d.Healthy(ctx); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return &session{d, d.life}, nil
}

func (d *database) ReadBack(ctx context.Context, keys []string) (map[string]string, error) {
	if err := d.Healthy(ctx); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	// The run asks for its owner key on its own, after all the others.
	if !slices.Equal(keys, []string{"owner"}) {
		d.passes++
		if d.plant.read != nil {
			d.plant.read(d, d.passes)
		}
	}
	found := map[string]string{}
	for _, k := range keys {
		if v, ok := d.rows[k]; ok {
			found[k] = v
		}
	}
	return found, nil
}

func (d *database) Prepare(context.Context) error { return nil }

func (d *database) Fire(context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.crashed, d.atCrash = true, len(d.said)
	d.up = time.Now().Add(outage)
	d.old = maps.Clone(d.rows)
	d.life++
	if d.plant.crash != nil {
		d.plant.crash(d)
	}
	return nil
}

func (d *database) Proof(context.Context) (string, error) {
	time.Sleep(outage)
	return "the pretend database went down and came back", nil
}

type session struct {
	d    *database
	life int
}

func (s *session) Close() error { return nil }

func (s *session) Write(_ context.Context, key, value string) error {
	time.Sleep(time.Millisecond)
	d := s.d
	d.mu.Lock()
	defer d.mu.Unlock()
	if s.life != d.life {
		return errDown
	}
	if key == "owner" {
		d.rows[key] = value
		return nil
	}
	var id core.Write
	if _, err := fmt.Sscanf(value, d.run+"/%d/%d/%d/", &id.W, &id.K, &id.N); err != nil {
		return err
	}
	d.said = append(d.said, id)
	if d.plant.forget == nil || !d.plant.forget(d, id) {
		d.rows[key] = value
	}
	return nil
}
