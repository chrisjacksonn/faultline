// Package golden holds small handmade logs together with the right answer for
// each, worked out by hand from DESIGN.md. Every checker has to get all of them
// right. The same logs are in testdata for checkers that aren't written in Go.
package golden

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Case is one log and what a checker has to say about it.
type Case struct {
	Name  string
	Shows string // what the log is there to test
	Log   []byte
	Want  Want
}

// Want is the right answer. For an invalid or stuck run, only Outcome and Missing
// count.
type Want struct {
	Outcome    core.Outcome `json:"outcome"`
	Confirmed  int          `json:"confirmed"`
	Unknown    int          `json:"unknown"`
	Keys       int          `json:"keys"`
	Lost       int          `json:"lost"`
	LostKeys   int          `json:"lost_keys"`
	Late       int          `json:"late"`
	Downtime   int64        `json:"downtime"`
	Worst      int64        `json:"worst"`
	Total      int64        `json:"total"`
	Writers    []int64      `json:"writers"` // each writer's downtime, writer 1 first
	Untouched  int          `json:"untouched"`
	LostWrites []core.Write `json:"lost_writes"`
	LateWrites []core.Write `json:"late_writes"`
	Missing    int          `json:"missing"`
}

// scene is a log being put together. Times are in milliseconds.
type scene struct {
	id      string
	writers int
	recs    []core.Record
	reads   map[[3]int]*string // pass, writer, key
	hide    map[[3]int]bool    // read lines to leave out
	noBeat  func(ms int) bool
	readAt  []int // when each read happens; the first one is at index 1
	endAt   int
	end     *core.Record
	raw     func([]byte) []byte
}

func (s *scene) at(ms int, r core.Record) {
	r.T = int64(ms) * int64(time.Millisecond)
	s.recs = append(s.recs, r)
}

func (s *scene) send(ms, w, k, n int) { s.at(ms, core.Record{E: core.EvSend, W: w, K: k, N: n}) }
func (s *scene) ok(ms, w, k, n int) {
	s.at(ms, core.Record{E: core.EvOK, W: w, K: k, N: n})
	s.found(1, w, k, n)
	s.found(2, w, k, n)
}

// confirm adds a write that's confirmed 10 milliseconds after it was sent.
func (s *scene) confirm(ms, w, k, n int) {
	s.send(ms, w, k, n)
	s.ok(ms+10, w, k, n)
}

func (s *scene) unknown(ms, w, k, n int) {
	s.at(ms, core.Record{E: core.EvUnknown, W: w, K: k, N: n, Err: "timed out"})
}

// found makes read p of a key return write n, or nothing if n is 0.
func (s *scene) found(p, w, k, n int) {
	if n == 0 {
		s.reads[[3]int{p, w, k}] = nil
		return
	}
	s.text(p, w, k, core.Value(s.id, core.Write{W: w, K: k, N: n}))
}

func (s *scene) text(p, w, k int, v string) { s.reads[[3]int{p, w, k}] = &v }

// readAgain adds one more read that finds the same as the last one.
func (s *scene) readAgain(ms int) {
	last := len(s.readAt) - 1
	for id, v := range maps.Clone(s.reads) {
		if id[0] == last {
			s.reads[[3]int{last + 1, id[1], id[2]}] = v
		}
	}
	s.readAt = append(s.readAt, ms)
	s.endAt = ms + 1000
}

// drop removes the lines that match.
func (s *scene) drop(match func(core.Record) bool) { s.recs = slices.DeleteFunc(s.recs, match) }

// moveRead gives one line of a read a time of its own.
func (s *scene) moveRead(ms, p, w, k int) {
	s.hide[[3]int{p, w, k}] = true
	s.at(ms, core.Record{E: core.EvRead, P: p, W: w, K: k, V: s.reads[[3]int{p, w, k}]})
}

// neverBack makes it a run that got stuck before anything was read.
func neverBack(s *scene) {
	s.drop(is(core.EvCrashed))
	s.drop(func(r core.Record) bool { return r.K == 2 })
	clear(s.reads)
	s.end.S = core.EndStuck
}

// normal is the run that most cases start from. Three writers each confirm two
// writes on key 1, the crash command goes out at 10 seconds, write 3 is unknown,
// and each writer then confirms two writes on key 2. Writer 1 is back at 14
// seconds, writer 2 at 15 and writer 3 at 17, so they were down for 4.5, 5.5 and
// 7.5 seconds.
func normal() *scene {
	s := &scene{id: "fake-default-failover-0001", writers: 3, reads: map[[3]int]*string{}, hide: map[[3]int]bool{}, readAt: []int{0, 20_000, 80_000}, endAt: 81_000}
	s.at(10_000, core.Record{E: core.EvCrash})
	s.at(13_000, core.Record{E: core.EvCrashed, Note: "the pretend database went down and came back"})
	for w, back := range map[int]int{1: 14_000, 2: 15_000, 3: 17_000} {
		s.confirm(9_000, w, 1, 1)
		s.confirm(9_500, w, 1, 2)
		s.send(10_010, w, 1, 3)
		s.unknown(11_010, w, 1, 3)
		s.confirm(back, w, 2, 4)
		s.confirm(back+500, w, 2, 5)
	}
	return s
}

const ms = int64(time.Millisecond)

// fine is the right answer for normal: 4 confirmed and 1 unknown per writer, on
// two keys.
var fine = Want{Outcome: core.Valid, Confirmed: 12, Unknown: 3, Keys: 6, Downtime: 5500 * ms, Worst: 7500 * ms, Total: 5500 * ms, Writers: downtimes(4500, 5500, 7500)}

// downtimes is each writer's downtime, from milliseconds.
func downtimes(millis ...int64) []int64 {
	for i := range millis {
		millis[i] *= ms
	}
	return millis
}

func lost(keys int, writes ...core.Write) Want {
	w := fine
	w.Lost, w.LostKeys, w.LostWrites = len(writes), keys, writes
	return w
}

func late(writes ...core.Write) Want {
	w := fine
	w.Late, w.LateWrites = len(writes), writes
	return w
}

var (
	invalid = Want{Outcome: core.Invalid}
	stuck   = Want{Outcome: core.Stuck}
)

func is(e core.Event) func(core.Record) bool {
	return func(r core.Record) bool { return r.E == e }
}

func with(w Want, change func(*Want)) Want {
	change(&w)
	return w
}

// change replaces the first place where old is in the log.
func change(old, new string) func([]byte) []byte {
	return func(log []byte) []byte {
		if !bytes.Contains(log, []byte(old)) {
			panic("no line has " + old)
		}
		return bytes.Replace(log, []byte(old), []byte(new), 1)
	}
}

// example is the log in DESIGN.md.
func example() Case {
	s := &scene{id: "aurora-default-failover-0007", writers: 1, reads: map[[3]int]*string{}, hide: map[[3]int]bool{}, endAt: 164_050}
	s.confirm(9_000, 1, 1, 1)
	s.confirm(9_500, 1, 1, 2)
	s.at(10_000, core.Record{E: core.EvCrash})
	s.send(10_010, 1, 1, 3)
	s.unknown(11_010, 1, 1, 3)
	s.at(13_000, core.Record{E: core.EvCrashed, Note: "the writer moved from instance 1 to instance 2"})
	s.confirm(14_000, 1, 2, 4)
	// Write 4 is gone on the second read, so there's a third one.
	for p, at := range map[int]int{1: 44_020, 2: 104_030, 3: 164_040} {
		v := core.Value(s.id, core.Write{W: 1, K: 1, N: 3})
		s.at(at, core.Record{E: core.EvRead, P: p, W: 1, K: 1, V: &v})
	}
	v := core.Value(s.id, core.Write{W: 1, K: 2, N: 4})
	s.at(44_020, core.Record{E: core.EvRead, P: 1, W: 1, K: 2, V: &v})
	s.at(104_030, core.Record{E: core.EvRead, P: 2, W: 1, K: 2})
	s.at(164_040, core.Record{E: core.EvRead, P: 3, W: 1, K: 2})
	clear(s.reads)
	s.end = &core.Record{E: core.EvEnd, S: core.EndDone}
	return Case{
		Name: "example", Shows: "the example in DESIGN.md", Log: s.bytes(),
		Want: Want{Outcome: core.Valid, Confirmed: 3, Unknown: 1, Keys: 2, Lost: 1, LostKeys: 1, Downtime: 4500 * ms, Worst: 4500 * ms, Total: 4500 * ms,
			Writers: downtimes(4500), LostWrites: []core.Write{{W: 1, K: 2, N: 4}}},
	}
}

// bytes puts the lines in order of time and adds the start line, the reads, the
// end line, and a beat every second. That's as few as a valid run may have, so
// every log also tests that exactly a second between two beats is allowed.
func (s *scene) bytes() []byte {
	for id, v := range s.reads {
		if !s.hide[id] {
			s.at(s.readAt[id[0]], core.Record{E: core.EvRead, P: id[0], W: id[1], K: id[2], V: v})
		}
	}
	for t := 0; t < s.endAt; t += 1000 {
		if s.noBeat == nil || !s.noBeat(t) {
			s.at(t, core.Record{E: core.EvBeat})
		}
	}
	slices.SortStableFunc(s.recs, func(a, b core.Record) int {
		for _, d := range []int64{a.T - b.T, int64(a.P - b.P), int64(a.W - b.W), int64(a.K - b.K), int64(a.N - b.N)} {
			if d != 0 {
				return int(d / max(d, -d))
			}
		}
		return 0
	})
	settings := core.Defaults()
	settings.Writers = s.writers
	start := core.Record{E: core.EvStart, Run: &core.RunInfo{
		Format: core.Format, ID: s.id, Target: "fake", Setup: "default", Crash: core.Failover,
		Started: time.Date(2027, 1, 2, 15, 4, 5, 0, time.UTC), Tool: "golden", Settings: settings,
		Info: core.Info{Engine: "handmade", Size: "none"},
	}}
	recs := append([]core.Record{start}, s.recs...)
	if s.end != nil {
		s.end.T = int64(s.endAt) * ms
		recs = append(recs, *s.end)
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			panic(err)
		}
	}
	if s.raw != nil {
		return s.raw(b.Bytes())
	}
	return b.Bytes()
}
