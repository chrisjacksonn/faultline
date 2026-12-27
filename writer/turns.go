package writer

import "time"

// timerSlack is how late a timer may wake a writer without it counting as late.
// Timers on Linux fire up to 1ms after they were asked to.
const timerSlack = 5 * time.Millisecond

// turns says when one writer may write next. Each writer has moments of its own,
// every apart and between those of the others, and keeps going back to them.
// Counting from the last write instead would leave all the writers writing at the
// same moment after a pause had held them all up.
type turns struct {
	first  time.Time // the writer's first moment
	every  time.Duration
	next   time.Time   // the moment for the next write, zero before the first one
	recent []time.Time // when the last writes went out, one second's worth
	sends  int
}

// after returns the writer's first moment that isn't before t.
func (u *turns) after(t time.Time) time.Time {
	n := (t.Sub(u.first) + u.every - 1) / u.every
	return u.first.Add(n * u.every)
}

// due returns when to send the next write. It's in the past if the writer is late.
func (u *turns) due(now time.Time) time.Time {
	if u.next.IsZero() {
		u.next = u.after(now)
	}
	// The write one second's worth back has to be a second old, or there would be
	// more than the setting allows in one second.
	free := u.recent[u.sends%len(u.recent)].Add(time.Second)
	for free.Sub(u.next) > timerSlack {
		u.next = u.next.Add(u.every)
	}
	if free.After(u.next) {
		return free
	}
	return u.next
}

// sent notes a write that goes out now. waited says whether the writer was early
// enough to wait for its moment.
func (u *turns) sent(now time.Time, waited bool) {
	u.recent[u.sends%len(u.recent)] = now
	u.sends++
	if waited && now.Sub(u.next) <= timerSlack {
		// Going by the moment and not by now, so late timers don't add up.
		u.next = u.next.Add(u.every)
	} else {
		// A late write goes out at once, and the one after it at the next moment
		// that leaves a whole gap, so there's never a burst.
		u.next = u.after(now.Add(u.every))
	}
}
