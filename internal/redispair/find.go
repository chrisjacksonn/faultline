package redispair

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// reuse is how long a question is shared before the nodes are asked again.
const reuse = 100 * time.Millisecond

// ErrNoPrimary comes with what each node said last.
var ErrNoPrimary = errors.New("couldn't find a primary that takes writes")

// answer is what a node said to one question.
type answer struct {
	node        Node
	asked, came time.Time // when the question was sent and when this came back
	state       State
	err         error
	taken       bool // a search that had waited has gone with it
}

// search returns the first node that says it's the primary. It keeps asking both
// until ctx ends, because a replica can be promoted while the other node is waited
// for. All the searches share their questions, and every one hears every answer.
func (p *Pair) search(ctx context.Context) (Node, error) {
	began := time.Now()
	for {
		p.mu.Lock()
		p.askAgain()
		n, found := p.pick(began)
		next, news := p.asked.Add(reuse), p.news
		p.mu.Unlock()
		if found {
			return n, nil
		}
		select {
		case <-news:
		case <-time.After(time.Until(next)):
		case <-ctx.Done():
			return Node{}, because(ctx, p.lastHeard(began))
		}
	}
}

// askAgain asks both nodes, unless that was done within reuse. So however many
// writers are waiting, a small server that is still starting isn't flooded. It
// doesn't matter if the last question has no answer yet: it may have been sent
// while the node was away, and then none will ever come. The caller holds the lock.
func (p *Pair) askAgain() {
	if time.Since(p.asked) < reuse {
		return
	}
	p.asked = time.Now()
	for _, n := range p.nodes {
		go p.question(n, p.asked)
	}
}

// question asks a node and tells everybody who is searching. It may get its answer
// after later questions were sent, so a node that is slow is heard too.
func (p *Pair) question(n Node, asked time.Time) {
	// Not a caller's context: other writers are waiting for this answer too.
	ctx, cancel := context.WithTimeout(context.Background(), core.Defaults().OpenTimeout)
	defer cancel()
	s, err := p.Probe(ctx, n)

	p.mu.Lock()
	defer p.mu.Unlock()
	a := &answer{node: n, asked: asked, came: time.Now(), state: s, err: err}
	p.saw(*a)
	// A question from the time when the node was away runs out of time long after a
	// later one was answered, and that isn't news.
	if last := p.said[n.Name]; last == nil || asked.After(last.asked) {
		p.said[n.Name] = a
		close(p.news)
		p.news = make(chan struct{})
	}
}

// pick returns a primary that a search may go with, if it began at this time.
//
// In a long outage 50 searches are waiting. If they all went with the first good
// answer, a small server would get 50 logins at once in the moment it's back, and
// nobody would get in before most of them are done. So each answer lets go those
// who have only just begun, and one of the others. The first writer that gets in
// tells the rest, and they begin again. The caller holds the lock.
func (p *Pair) pick(began time.Time) (Node, bool) {
	for _, n := range p.nodes {
		a := p.said[n.Name]
		if a == nil || !p.current(*a) {
			continue
		}
		if a.came.Before(began) && time.Since(a.asked) >= reuse {
			continue // too old to share
		}
		if justBegun := a.asked.Sub(began) < reuse; justBegun {
			return n, true
		}
		if !a.taken {
			a.taken = true
			return n, true
		}
	}
	return Node{}, false
}

// lastHeard is the error of a search that began at this time and found nothing.
func (p *Pair) lastHeard(began time.Time) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var answers []answer
	for _, n := range p.nodes {
		a := answer{node: n, err: errors.New("no answer yet")}
		if last := p.said[n.Name]; last != nil && !last.came.Before(began) {
			a = *last
		}
		answers = append(answers, a)
	}
	return noPrimary(answers)
}

func noPrimary(answers []answer) error {
	err := ErrNoPrimary
	for _, a := range answers {
		if a.err != nil {
			err = fmt.Errorf("%w; %s: %w", err, a.node.Name, a.err)
		} else {
			err = fmt.Errorf("%w; %s: %s", err, a.node.Name, a.state)
		}
	}
	return err
}

// saw remembers which node was last seen going from replica to primary. Both were
// asked before the writers started, so whoever takes over later is noticed. The
// caller holds the lock.
func (p *Pair) saw(a answer) {
	name := a.node.Name
	before, known := p.roles[name]
	if a.err != nil || known && a.asked.Before(before.asked) {
		return // it says nothing about the role, or it's old news
	}
	p.roles[name] = a
	switch {
	case a.state.Primary && known && !before.state.Primary:
		p.newest = name
	case !a.state.Primary && p.newest == name:
		p.newest = ""
	}
}

// current says whether a is from a primary that takes writes and that the other node
// hasn't taken over from. An old primary that was cut off can go on calling itself one,
// and even go on confirming writes. The caller holds the lock.
func (p *Pair) current(a answer) bool {
	return a.err == nil && a.state.Primary && !a.state.Down && (p.newest == "" || p.newest == a.node.Name)
}

// look asks these nodes right now and waits for all the answers. It's for the
// calls that aren't timed, which need to know about both nodes.
func (p *Pair) look(ctx context.Context, nodes []Node) []answer {
	ctx, cancel := context.WithTimeout(ctx, core.Defaults().OpenTimeout)
	defer cancel()
	answers, asked := make([]answer, len(nodes)), time.Now()
	var wg sync.WaitGroup
	for i, n := range nodes {
		wg.Go(func() {
			s, err := p.Probe(ctx, n)
			answers[i] = answer{node: n, asked: asked, state: s, err: err}
		})
	}
	wg.Wait()
	return answers
}

// only returns the one node of these that is the primary. If two are, nobody can
// tell which of them has the writes, and that's an error.
func (p *Pair) only(answers ...answer) (Node, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range answers {
		p.saw(a)
	}
	var found []Node
	for _, a := range answers {
		if p.current(a) {
			found = append(found, a.node)
		}
	}
	switch len(found) {
	case 0:
		return Node{}, noPrimary(answers)
	case 1:
		return found[0], nil
	}
	return Node{}, fmt.Errorf("%s and %s both say that they're the primary", found[0].Name, found[1].Name)
}

// Primary returns the node that is the primary right now.
func (p *Pair) Primary(ctx context.Context) (Node, error) {
	return p.only(p.look(ctx, p.Nodes())...)
}

// Successor returns the node that has taken over from old, or an error if none
// has. It doesn't ask old, which can be silent, or cut off and still calling itself
// the primary. Neither changes what the other node says.
func (p *Pair) Successor(ctx context.Context, old Node) (Node, error) {
	others := slices.DeleteFunc(p.Nodes(), func(n Node) bool { return n.Name == old.Name })
	return p.only(p.look(ctx, others)...)
}

const (
	// FailoverTries is how often to ask AWS for a failover. Soon after a cluster has
	// recovered it can turn one down, and somebody else needed up to 4 tries like these.
	FailoverTries = 4
	triesApart    = 30 * time.Second
)

// Again waits and then sends the crash command once more. That's for a command that AWS
// turned down because it came too early, so nothing has crashed yet. But the log only has
// the time of the first one, and whatever goes wrong after that would pass for the crash.
// So Again returns an error if the primary has moved by itself, or if a write has failed
// since then, which is when a writer looks for the primary.
func (p *Pair) Again(ctx context.Context, old Node, first time.Time, send func(context.Context) error) error {
	if err := core.Sleep(ctx, triesApart); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, triesApart)
	defer cancel()
	if n, err := p.Successor(ctx, old); err == nil {
		return fmt.Errorf("the primary moved from %s to %s before AWS took the crash command", old.Name, n.Name)
	}
	p.mu.Lock()
	failed := p.asked.After(first)
	p.mu.Unlock()
	if failed {
		return errors.New("a write failed before AWS took the crash command")
	}
	return send(ctx)
}

// OnTry says in the note which try worked, and how long after the first it was sent.
func OnTry(n int, after time.Duration, why string) string {
	if n < 2 {
		return ""
	}
	return fmt.Sprintf(" on try %d, sent %s after the first because %s", n, after.Round(time.Second), why)
}
