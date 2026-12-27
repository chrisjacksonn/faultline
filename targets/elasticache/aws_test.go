package elasticache

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	trailtypes "github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
	ec "github.com/aws/aws-sdk-go-v2/service/elasticache"
	"github.com/aws/aws-sdk-go-v2/service/elasticache/types"
	"github.com/aws/aws-sdk-go-v2/service/fis"
	fistypes "github.com/aws/aws-sdk-go-v2/service/fis/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/limit"
	"github.com/chrisjacksonn/faultline/internal/redispair"
)

// pretend is an AWS account with one replication group of two nodes, a and b.
type pretend struct {
	mu sync.Mutex

	primary    string
	addr       map[string]string
	zone       map[string]string
	status     string // of the group
	nodeStatus string
	durability types.EffectiveDurability

	fireErr    error   // what TestFailover or StartExperiment answers
	early      []error // what the first calls of TestFailover answer
	ignore     bool    // accept the failover and never do it
	experiment fistypes.ExperimentStatus
	code       string // why the experiment failed
	invalid    int    // how many experiments FIS starts before it takes the group as its target
	unsure     bool   // from the second experiment on, the answer to its start never comes
	trail      []trailtypes.Event
	earlier    []fistypes.ExperimentSummary
	events     []types.Event

	fired    int
	refused  time.Time // when FIS says that the last invalid target was one
	template string
	attempts int // how many tries the SDK was told to make
}

const takesOver = 20 * time.Second // from the command to the promotion

func newPretend() *pretend {
	return &pretend{
		primary:    "a",
		addr:       map[string]string{"a": "127.0.0.1:1", "b": "127.0.0.1:2"},
		zone:       map[string]string{"a": "zone-1", "b": "zone-2"},
		status:     "available",
		nodeStatus: "available",
		experiment: fistypes.ExperimentStatusRunning,
	}
}

// target is what New would make on AWS, with the nodes pretended too.
func (p *pretend) target(t *testing.T, stateDir string) (*Target, map[core.CrashType]core.Injector) {
	t.Helper()
	cfg := core.Config{Region: "nowhere-1", StateDir: stateDir, IDs: map[string]string{
		"group": "g", "template-zone-1": "cut-zone-1", "template-zone-2": "cut-zone-2",
	}}
	target, injectors, err := newOnAWS(t.Context(), cfg, setups["valkey"], &clients{p, p, p})
	if err != nil {
		t.Fatal(err)
	}
	target.(*Target).Probe = p.probe
	return target.(*Target), injectors
}

func (p *pretend) probe(_ context.Context, n redispair.Node) (redispair.State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n.Name == p.primary {
		return redispair.State{Primary: true}, nil
	}
	return redispair.State{LinkUp: true}, nil
}

func (p *pretend) promote() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.primary = map[string]string{"a": "b", "b": "a"}[p.primary]
}

func (p *pretend) complete() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.experiment = fistypes.ExperimentStatusCompleted
}

func (p *pretend) DescribeReplicationGroups(context.Context, *ec.DescribeReplicationGroupsInput, ...func(*ec.Options)) (*ec.DescribeReplicationGroupsOutput, error) {
	return &ec.DescribeReplicationGroupsOutput{ReplicationGroups: []types.ReplicationGroup{{
		Status:              &p.status,
		CacheNodeType:       aws.String("cache.t4g.micro"),
		EffectiveDurability: p.durability,
		MultiAZ:             types.MultiAZStatusEnabled,
		AutomaticFailover:   types.AutomaticFailoverStatusEnabled,
		MemberClusters:      []string{"a", "b"},
	}}}, nil
}

func (p *pretend) DescribeCacheClusters(_ context.Context, in *ec.DescribeCacheClustersInput, _ ...func(*ec.Options)) (*ec.DescribeCacheClustersOutput, error) {
	name := *in.CacheClusterId
	host, port, err := net.SplitHostPort(p.addr[name])
	if err != nil {
		return nil, err
	}
	number, err := strconv.Atoi(port)
	if err != nil {
		return nil, err
	}
	return &ec.DescribeCacheClustersOutput{CacheClusters: []types.CacheCluster{{
		CacheClusterStatus:        &p.nodeStatus,
		PreferredAvailabilityZone: aws.String(p.zone[name]),
		CacheNodes:                []types.CacheNode{{Endpoint: &types.Endpoint{Address: &host, Port: aws.Int32(int32(number))}}},
	}}}, nil
}

func (p *pretend) DescribeEvents(_ context.Context, in *ec.DescribeEventsInput, _ ...func(*ec.Options)) (*ec.DescribeEventsOutput, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := &ec.DescribeEventsOutput{}
	// The newest comes first, as in the example in AWS's documentation.
	for _, e := range slices.Backward(p.events) {
		if e.SourceType == in.SourceType && *e.SourceIdentifier == *in.SourceIdentifier && !e.Date.Before(*in.StartTime) {
			out.Events = append(out.Events, e)
		}
	}
	return out, nil
}

// log adds what AWS writes about the group, and logNode what it writes about a node.
func (p *pretend) log(messages ...string) {
	p.write(types.SourceTypeReplicationGroup, "g", messages...)
}

func (p *pretend) logNode(name, message string) {
	p.write(types.SourceTypeCacheCluster, name, message)
}

func (p *pretend) write(source types.SourceType, name string, messages ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range messages {
		p.events = append(p.events, types.Event{Date: aws.Time(time.Now()), Message: &m, SourceType: source, SourceIdentifier: &name})
	}
}

func (p *pretend) TestFailover(_ context.Context, _ *ec.TestFailoverInput, opts ...func(*ec.Options)) (*ec.TestFailoverOutput, error) {
	var o ec.Options
	for _, f := range opts {
		f(&o)
	}
	p.fired++
	p.attempts = o.Retryer.MaxAttempts()
	if p.fired <= len(p.early) {
		return nil, answered(400, p.early[p.fired-1])
	}
	if p.fireErr == nil {
		p.log("Test Failover API called for node group 0001", "Snapshot succeeded")
		if !p.ignore {
			time.AfterFunc(takesOver, p.promote)
		}
	}
	return &ec.TestFailoverOutput{}, p.fireErr
}

// StartExperiment cuts the power in the template's zone. It only matters if the
// primary is there.
func (p *pretend) StartExperiment(ctx context.Context, in *fis.StartExperimentInput, opts ...func(*fis.Options)) (*fis.StartExperimentOutput, error) {
	var o fis.Options
	for _, f := range opts {
		f(&o)
	}
	p.fired++
	p.attempts = o.Retryer.MaxAttempts()
	p.template = *in.ExperimentTemplateId
	if p.fireErr != nil {
		return nil, p.fireErr
	}
	if p.fired <= p.invalid {
		p.refused = time.Now().Add(17 * time.Second) // the longest that somebody else measured
		return &fis.StartExperimentOutput{Experiment: &fistypes.Experiment{Id: aws.String("invalid")}}, nil
	}
	time.AfterFunc(takesOver, func() {
		p.mu.Lock()
		hit := p.experiment == fistypes.ExperimentStatusRunning && p.template == "cut-"+p.zone[p.primary]
		p.mu.Unlock()
		if hit {
			p.promote()
		}
	})
	if p.unsure && p.fired > 1 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &fis.StartExperimentOutput{Experiment: &fistypes.Experiment{Id: aws.String("e1")}}, nil
}

func (p *pretend) GetExperiment(_ context.Context, in *fis.GetExperimentInput, _ ...func(*fis.Options)) (*fis.GetExperimentOutput, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	status, code := p.experiment, p.code
	if *in.Id == "invalid" && time.Now().After(p.refused) {
		status, code = fistypes.ExperimentStatusFailed, "InvalidTarget"
	}
	return &fis.GetExperimentOutput{Experiment: &fistypes.Experiment{State: &fistypes.ExperimentState{
		Status: status,
		Error:  &fistypes.ExperimentError{Code: &code, AccountId: aws.String("123456789012")},
	}}}, nil
}

// Both lists come one item to a page.
func (p *pretend) ListExperiments(_ context.Context, in *fis.ListExperimentsInput, _ ...func(*fis.Options)) (*fis.ListExperimentsOutput, error) {
	items, next := page(p.earlier, in.NextToken)
	return &fis.ListExperimentsOutput{Experiments: items, NextToken: next}, nil
}

func (p *pretend) LookupEvents(_ context.Context, in *cloudtrail.LookupEventsInput, _ ...func(*cloudtrail.Options)) (*cloudtrail.LookupEventsOutput, error) {
	items, next := page(p.trail, in.NextToken)
	return &cloudtrail.LookupEventsOutput{Events: items, NextToken: next}, nil
}

func page[T any](all []T, token *string) ([]T, *string) {
	i, _ := strconv.Atoi(aws.ToString(token))
	if i >= len(all) {
		return nil, nil
	}
	if i+1 < len(all) {
		return all[i : i+1], aws.String(strconv.Itoa(i + 1))
	}
	return all[i:], nil
}

// answered is an error that AWS sent back, with its HTTP status.
func answered(status int, err error) error {
	return &smithyhttp.ResponseError{Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}}, Err: err}
}

// crashOnce does what the run does with an injector, and gives the proof 15 minutes.
func crashOnce(t *testing.T, in core.Injector, between ...func()) (string, error) {
	t.Helper()
	if err := in.Prepare(t.Context()); err != nil {
		return "", err
	}
	for _, f := range between {
		f()
	}
	if err := in.Fire(t.Context()); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	return in.Proof(ctx)
}

func TestFailoverWorks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		_, injectors := p.target(t, t.TempDir())
		in := injectors[core.Failover]
		// Twice, because the two nodes take turns.
		for _, want := range []string{"from node a to node b", "from node b to node a"} {
			start := time.Now()
			note, err := crashOnce(t, in)
			if err != nil || !strings.Contains(note, want) || !strings.Contains(note, "Test Failover API called") {
				t.Errorf("want %q, got %q, %v", want, note, err)
			}
			if strings.Contains(note, "Snapshot") {
				t.Errorf("the note has events that don't matter: %q", note)
			}
			if took := time.Since(start); took < takesOver {
				t.Errorf("proof after %s, before anything had changed", took)
			}
		}
		if p.attempts != 1 {
			t.Errorf("the SDK may try TestFailover %d times", p.attempts)
		}
	})
}

func TestFailoverThatNeverHappens(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		p.ignore = true
		_, injectors := p.target(t, t.TempDir())
		if note, err := crashOnce(t, injectors[core.Failover]); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %q, %v", note, err)
		}
	})
}

func TestPowerCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		_, injectors := p.target(t, t.TempDir())
		in := injectors[core.PowerCut]
		for _, c := range []struct{ template, note string }{
			{"cut-zone-1", "zone zone-1, and the primary moved from node a to node b"},
			{"cut-zone-2", "zone zone-2, and the primary moved from node b to node a"},
		} {
			note, err := crashOnce(t, in)
			if err != nil || p.template != c.template || !strings.Contains(note, c.note) {
				t.Errorf("template %s, note %q, %v", p.template, note, err)
			}
		}
		if p.attempts != 1 {
			t.Errorf("the SDK may try StartExperiment %d times", p.attempts)
		}
	})
}

// The power goes in the zone that the replica is in. The experiment completes
// and nothing fails over.
func TestPowerCutInTheWrongZone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		target, injectors := p.target(t, t.TempDir())
		target.cfg.IDs["template-zone-1"] = "cut-zone-2"
		time.AfterFunc(3*time.Minute, p.complete)
		if note, err := crashOnce(t, injectors[core.PowerCut]); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a completed experiment was taken as proof: %q, %v", note, err)
		}
	})
}

// The primary moves after Prepare looked, so the cut will miss it. The other
// node being the primary proves nothing then.
func TestPrimaryMovesBeforeThePowerCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		_, injectors := p.target(t, t.TempDir())
		note, err := crashOnce(t, injectors[core.PowerCut], p.promote)
		if err == nil || !strings.Contains(err.Error(), "before the power could go") {
			t.Errorf("got %q, %v", note, err)
		}
		time.Sleep(takesOver)
	})
}

// The primary fails over by itself 5 seconds after the power cut was asked for.
// AWS measured 42 seconds at the very least before the power goes, and FIS is
// still getting ready, so this can't be the cut. When the cut does come, it
// misses the new primary.
func TestPromotionThatIsTooSoonForAPowerCut(t *testing.T) {
	for name, c := range map[string]struct {
		experiment fistypes.ExperimentStatus
		goneFirst  bool // the old primary is already gone when the command is sent
	}{
		"until then it answered":             {fistypes.ExperimentStatusInitiating, false},
		"nobody was the primary for a while": {fistypes.ExperimentStatusInitiating, true},
		"the experiment hasn't even started": {fistypes.ExperimentStatusPending, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPretend()
				p.experiment = c.experiment
				target, injectors := p.target(t, t.TempDir())
				var gone atomic.Bool
				target.Probe = func(ctx context.Context, n redispair.Node) (redispair.State, error) {
					if n.Name == "a" && gone.Load() {
						return redispair.State{}, errors.New("connection refused")
					}
					return p.probe(ctx, n)
				}
				note, err := crashOnce(t, injectors[core.PowerCut], func() {
					gone.Store(c.goneFirst)
					time.AfterFunc(5*time.Second, p.promote)
				})
				if err == nil {
					t.Errorf("the experiment is still %s, and the proof is %q", p.experiment, note)
				}
				time.Sleep(takesOver)
			})
		})
	}
}

func TestExperimentThatFails(t *testing.T) {
	for name, c := range map[string]struct {
		status fistypes.ExperimentStatus
		code   string
		limit  bool
	}{
		"for some reason": {fistypes.ExperimentStatusFailed, "SomethingElse", false},
		"over the limit":  {fistypes.ExperimentStatusFailed, "QuotaExceededFailure", true},
		"cancelled":       {fistypes.ExperimentStatusCancelled, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPretend()
				p.experiment, p.code = c.status, c.code
				_, injectors := p.target(t, t.TempDir())
				start := time.Now()
				_, err := crashOnce(t, injectors[core.PowerCut])
				if err == nil || errors.Is(err, core.ErrLimit) != c.limit {
					t.Fatalf("got %v", err)
				}
				if strings.Contains(err.Error(), "123456789012") {
					t.Errorf("the error holds the account number: %v", err)
				}
				if took := time.Since(start); took > time.Minute {
					t.Errorf("it waited %s although the experiment was over", took)
				}

				// The next one works, but the answer to its start gets lost, so nobody
				// knows its name. The last one says nothing about it.
				time.Sleep(takesOver)
				p.fireErr = context.DeadlineExceeded
				note, err := crashOnce(t, injectors[core.PowerCut], func() { time.AfterFunc(takesOver, p.promote) })
				if err != nil || !strings.Contains(note, "from node a to node b") {
					t.Errorf("the next power cut: %q, %v", note, err)
				}
			})
		})
	}
}

// FIS can call a cluster an invalid target although AWS lists it as available. Nothing
// was cut then, so the tool asks again, but not for ever, and every try counts. If the
// answer to the second try gets lost, it may have worked, so there's no third.
func TestPowerCutThatFISWontTakeAtFirst(t *testing.T) {
	for name, c := range map[string]struct {
		invalid int
		unsure  bool
		sent    int
		says    string
	}{
		"once":                        {1, false, 2, "on try 2, sent 48s after the first because FIS hadn't"},
		"twice":                       {2, false, 3, "on try 3, sent 1m36s after the first because FIS hadn't"},
		"always":                      {9, false, 3, "InvalidTarget"},
		"once, and an answer is lost": {1, true, 2, "on try 2,"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, dir := newPretend(), t.TempDir()
				p.invalid, p.unsure = c.invalid, c.unsure
				_, injectors := p.target(t, dir)
				start := time.Now()
				note, err := crashOnce(t, injectors[core.PowerCut])
				if got := fmt.Sprint(note, err); !strings.Contains(got, c.says) || (err == nil) != (c.invalid < powerCutTries) {
					t.Errorf("got %q, %v, want %q", note, err, c.says)
				}
				if p.fired != c.sent {
					t.Errorf("%d power cuts were asked for, want %d", p.fired, c.sent)
				}
				if took := time.Since(start); took > 3*time.Minute {
					t.Errorf("it took %s", took)
				}
				count := limit.New(dir, "elasticache-power-cut-nowhere-1", powerCutsADay)
				for left := powerCutsADay - c.sent; left > 0; left-- {
					if err := count.Use(time.Now()); err != nil {
						t.Fatalf("%d were asked for, and %d too many were counted: %v", c.sent, left, err)
					}
				}
				if err := count.Check(time.Now()); err == nil {
					t.Error("not every try was counted")
				}
			})
		})
	}
}

// AWS can turn a failover down for a while after the last one, with one of three errors.
// Nothing crashed then, so the tool asks again, but not for ever, and only a failover that
// AWS took counts for the day.
func TestFailoverThatAWSWontDoAtFirst(t *testing.T) {
	group, node, notNow := &types.InvalidReplicationGroupStateFault{}, &types.InvalidCacheClusterStateFault{}, &types.TestFailoverNotAvailableFault{}
	for name, c := range map[string]struct {
		early []error
		says  string
		works bool
	}{
		"once":        {[]error{group}, "to node b on try 2, sent 30s after the first because AWS turned", true},
		"three times": {[]error{notNow, group, node}, "to node b on try 4, sent 1m30s after the first because AWS turned", true},
		"always":      {slices.Repeat([]error{notNow}, 9), "TestFailoverNotAvailableFault", false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, dir := newPretend(), t.TempDir()
				p.early = c.early
				_, injectors := p.target(t, dir)
				start := time.Now()
				note, err := crashOnce(t, injectors[core.Failover])
				if !strings.Contains(fmt.Sprint(note, err), c.says) || (err == nil) != c.works {
					t.Errorf("got %q, %v, want %q", note, err, c.says)
				}
				if want := min(len(c.early)+1, redispair.FailoverTries); p.fired != want {
					t.Errorf("AWS was asked %d times, want %d", p.fired, want)
				}
				// Asked every second, AWS would say no every time.
				if took := time.Since(start); took < time.Duration(p.fired-1)*30*time.Second || took > 3*time.Minute {
					t.Errorf("%d tries took %s", p.fired, took)
				}
				left := failoversADay
				if c.works {
					left--
				}
				count := limit.New(dir, "elasticache-test-failover", failoversADay)
				for ; left > 0; left-- {
					if err := count.Use(time.Now()); err != nil {
						t.Fatalf("with %d left: %v", left, err)
					}
				}
				if err := count.Check(time.Now()); err == nil {
					t.Error("the failover wasn't counted")
				}
			})
		})
	}
}

// AWS turns the first failover down at once, and the first two power cuts after 17 seconds
// each. The next try comes 30 seconds later. If the primary moves by itself or a write fails
// before AWS takes one, that isn't the crash.
func TestTroubleBeforeAWSTakesTheCommand(t *testing.T) {
	for name, c := range map[string]struct {
		crash        core.CrashType
		moves, fails time.Duration // from the first command until that happens, 0 if it never does
		sent         int           // how many commands
		says         string
	}{
		"failover, it moves right away":     {core.Failover, 100 * time.Millisecond, 0, 1, "moved from a to b before AWS took"},
		"failover, it moves in the pause":   {core.Failover, 25 * time.Second, 0, 1, "moved from a to b before AWS took"},
		"failover, a write fails":           {core.Failover, 0, 10 * time.Second, 1, "a write failed before AWS took"},
		"power cut, FIS says no after that": {core.PowerCut, 10 * time.Second, 0, 1, "by itself, and the FIS experiment is failed"},
		"power cut, FIS says no twice":      {core.PowerCut, 57 * time.Second, 0, 2, "by itself, and the FIS experiment is failed"},
		"power cut, it moves before we ask": {core.PowerCut, 17500 * time.Millisecond, 0, 1, "by itself, and the FIS experiment is failed"},
		"power cut, it moves in the pause":  {core.PowerCut, 25 * time.Second, 0, 1, "moved from a to b before AWS took"},
		"power cut, a write fails":          {core.PowerCut, 0, 10 * time.Second, 1, "a write failed before AWS took"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPretend()
				p.early, p.invalid = []error{&types.TestFailoverNotAvailableFault{}}, 2
				target, injectors := p.target(t, t.TempDir())
				var away atomic.Bool
				target.Probe = func(ctx context.Context, n redispair.Node) (redispair.State, error) {
					if away.Load() {
						return redispair.State{}, errors.New("i/o timeout")
					}
					return p.probe(ctx, n)
				}
				note, err := crashOnce(t, injectors[c.crash], func() {
					if c.moves > 0 {
						time.AfterFunc(c.moves, p.promote)
					}
					if c.fails > 0 {
						time.AfterFunc(c.fails, func() {
							away.Store(true)
							defer away.Store(false)
							ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
							defer cancel()
							if _, err := target.Open(ctx); err == nil {
								t.Error("a writer got in")
							}
						})
					}
				})
				if err == nil || !strings.Contains(err.Error(), c.says) || p.fired != c.sent {
					t.Errorf("got %q, %v after %d commands", note, err, p.fired)
				}
			})
		})
	}
}

func TestAnswersToTheCrashCommand(t *testing.T) {
	for name, c := range map[string]struct {
		crash core.CrashType
		err   error
		fails bool
		limit bool
	}{
		"failover refused":     {core.Failover, answered(404, &types.ReplicationGroupNotFoundFault{}), true, false},
		"failover limit":       {core.Failover, answered(400, &types.APICallRateForCustomerExceededFault{}), true, true},
		"failover timed out":   {core.Failover, context.DeadlineExceeded, false, false},
		"failover server down": {core.Failover, answered(503, errors.New("unavailable")), false, false},
		"power cut refused":    {core.PowerCut, answered(400, errors.New("no such template")), true, false},
		"power cut limit":      {core.PowerCut, answered(402, &fistypes.ServiceQuotaExceededException{}), true, true},
		"power cut timed out":  {core.PowerCut, context.DeadlineExceeded, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPretend()
			p.fireErr = c.err
			_, injectors := p.target(t, t.TempDir())
			in := injectors[c.crash]
			if err := in.Prepare(t.Context()); err != nil {
				t.Fatal(err)
			}
			err := in.Fire(t.Context())
			if (err != nil) != c.fails || errors.Is(err, core.ErrLimit) != c.limit {
				t.Errorf("Fire returned %v", err)
			}
			if p.fired != 1 {
				t.Errorf("the command was sent %d times", p.fired)
			}
		})
	}
}

// AWS turns a command down with more than one status: 402 is a quota, 403 a missing
// permission, 404 a cluster that isn't there and 409 a conflict. Nothing crashed, so
// the run mustn't wait 15 minutes for a proof.
func TestAWSCanRefuseInManyWays(t *testing.T) {
	for _, crash := range []core.CrashType{core.Failover, core.PowerCut} {
		for _, status := range []int{400, 402, 403, 404, 409, 429} {
			p := newPretend()
			_, injectors := p.target(t, t.TempDir())
			p.fireErr = answered(status, errors.New("no"))
			if _, err := crashOnce(t, injectors[crash]); err == nil || !errors.Is(err, p.fireErr) {
				t.Errorf("%s: AWS answered %d, and Fire says that the command may have worked: %v", crash, status, err)
			}
		}
	}
}

// The count can still be read here but not saved, as on a full disk. AWS's own
// records can't make up for that, because CloudTrail shows a call minutes later.
func TestACrashThatCannotBeCountedIsNotSent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write everywhere")
	}
	for _, crash := range []core.CrashType{core.Failover, core.PowerCut} {
		p, dir := newPretend(), t.TempDir()
		_, injectors := p.target(t, dir)
		if err := injectors[crash].Prepare(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(dir, 0o755) // or it can't be deleted
		if err := injectors[crash].Fire(t.Context()); err == nil || p.fired > 0 {
			t.Errorf("%s: nothing was counted, %d commands were sent, and Fire returned %v", crash, p.fired, err)
		}
	}
}

func TestFailoverLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		event := func(ago time.Duration, detail string) trailtypes.Event {
			return trailtypes.Event{EventSource: aws.String("elasticache.amazonaws.com"), EventTime: aws.Time(time.Now().Add(-ago)), CloudTrailEvent: &detail}
		}
		for i := range 14 {
			p.trail = append(p.trail, event(time.Duration(i+1)*time.Hour, `{}`))
		}
		// One that AWS turned down, which doesn't count.
		p.trail = append(p.trail, event(30*time.Minute, `{"errorCode":"InvalidReplicationGroupStateFault"}`))
		dir := t.TempDir()
		_, injectors := p.target(t, dir)
		in := injectors[core.Failover]
		if _, err := crashOnce(t, in); err != nil {
			t.Fatalf("the 15th: %v", err)
		}
		// A new process, with what the last one left in the file.
		_, injectors = p.target(t, dir)
		if err := injectors[core.Failover].Prepare(t.Context()); !errors.Is(err, core.ErrLimit) {
			t.Errorf("the 16th: %v", err)
		}
		if err := in.Fire(t.Context()); !errors.Is(err, core.ErrLimit) || p.fired != 1 {
			t.Errorf("Fire over the limit returned %v after %d commands", err, p.fired)
		}
	})
}

func TestPowerCutLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		ran := func(ago time.Duration) {
			p.earlier = append(p.earlier, fistypes.ExperimentSummary{CreationTime: aws.Time(time.Now().Add(-ago))})
		}
		ran(25 * time.Hour) // too long ago to count
		for i := range 19 {
			ran(time.Duration(i+1) * time.Hour)
		}
		dir := t.TempDir()
		_, injectors := p.target(t, dir)
		// Looking doesn't use any of the limit up.
		for range 3 {
			if err := injectors[core.PowerCut].Prepare(t.Context()); err != nil {
				t.Fatalf("with 19 used: %v", err)
			}
		}
		if _, err := crashOnce(t, injectors[core.PowerCut]); err != nil {
			t.Fatalf("the 20th: %v", err)
		}
		if err := injectors[core.PowerCut].Prepare(t.Context()); !errors.Is(err, core.ErrLimit) {
			t.Errorf("the 21st: %v", err)
		}
	})
}

// There may be nothing left for a second try. A power cut without a target counts, so that
// can have been the day's last one. A failover that AWS turned down doesn't count, but
// another cluster can take the last one in the pause.
func TestNoSecondTryOverTheLimit(t *testing.T) {
	for crash, c := range map[core.CrashType]struct {
		name string
		aDay int
	}{
		core.Failover: {"elasticache-test-failover", failoversADay},
		core.PowerCut: {"elasticache-power-cut-nowhere-1", powerCutsADay},
	} {
		t.Run(string(crash), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, dir := newPretend(), t.TempDir()
				p.early, p.invalid = []error{&types.TestFailoverNotAvailableFault{}}, 1
				count := limit.New(dir, c.name, c.aDay)
				use := func() {
					if err := count.Use(time.Now()); err != nil {
						t.Error(err)
					}
				}
				for range c.aDay - 1 {
					use()
				}
				_, injectors := p.target(t, dir)
				_, err := crashOnce(t, injectors[crash], func() {
					if crash == core.Failover {
						time.AfterFunc(10*time.Second, use)
					}
				})
				if !errors.Is(err, core.ErrLimit) || p.fired != 1 {
					t.Errorf("after %d commands: %v", p.fired, err)
				}
			})
		})
	}
}

// AWS turns a crash command down while it's changing the group, and a new tag is
// enough for that. Such a call crashed nothing, and Prepare doesn't count the
// ones that it finds in CloudTrail, so a full day's crashes have to be left.
func TestARefusedCommandIsNotCounted(t *testing.T) {
	for crash, aDay := range map[core.CrashType]int{core.Failover: failoversADay, core.PowerCut: powerCutsADay} {
		t.Run(string(crash), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newPretend()
				_, injectors := p.target(t, t.TempDir())
				in := injectors[crash]

				p.fireErr = answered(400, errors.New("the group is being modified"))
				if _, err := crashOnce(t, in); err == nil || errors.Is(err, core.ErrLimit) {
					t.Fatalf("a command that AWS turned down: %v", err)
				}
				p.fireErr = nil
				for n := 1; n <= aDay; n++ {
					if _, err := crashOnce(t, in); err != nil {
						t.Fatalf("crash %d of the %d that AWS allows: %v", n, aDay, err)
					}
				}
			})
		})
	}
}

// If both nodes are the primary or neither is, nobody could take over. The proof would
// wait for that until the run is over, after one of the day's crashes is spent.
func TestPrepareNeedsOnePrimary(t *testing.T) {
	for name, says := range map[string]redispair.State{
		"two primaries": {Primary: true},
		"two replicas":  {LinkUp: true},
	} {
		target, injectors := newPretend().target(t, t.TempDir())
		target.Probe = func(context.Context, redispair.Node) (redispair.State, error) { return says, nil }
		for crash, in := range injectors {
			if err := in.Prepare(t.Context()); err == nil {
				t.Errorf("a %s was prepared with %s", crash, name)
			}
		}
	}
}

func TestHealthyAsksAWSToo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for name, spoil := range map[string]func(*pretend){
			"":                 func(*pretend) {},
			"modifying":        func(p *pretend) { p.status = "modifying" },
			"rebooting":        func(p *pretend) { p.nodeStatus = "rebooting cluster nodes" },
			"in the same zone": func(p *pretend) { p.zone["b"] = "zone-1" },
		} {
			p := newPretend()
			target, _ := p.target(t, t.TempDir())
			spoil(p)
			err := target.Healthy(t.Context())
			if (name == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), name) {
				t.Errorf("%q: %v", name, err)
			}
		}
	})
}

// TestHealthyWaitsForTheOldPrimary has AWS call the group available after a failover,
// although the server that used to be the primary isn't back yet. That can take 10
// minutes, and it's when a failover can undo itself, so the last read waits for it.
func TestHealthyWaitsForTheOldPrimary(t *testing.T) {
	for _, c := range []struct {
		old     string
		says    redispair.State
		err     error
		healthy bool
	}{
		{old: "silent", err: errors.New("no answer")},
		{old: "still a primary", says: redispair.State{Primary: true}},
		{old: "a replica without its data", says: redispair.State{}},
		{old: "a good replica", says: redispair.State{LinkUp: true}, healthy: true},
	} {
		target, _ := newPretend().target(t, t.TempDir())
		target.Probe = func(_ context.Context, n redispair.Node) (redispair.State, error) {
			if n.Name == "a" {
				return c.says, c.err
			}
			return redispair.State{Primary: true}, nil
		}
		if err := target.Healthy(t.Context()); (err == nil) != c.healthy {
			t.Errorf("the old primary is %s, and Healthy says: %v", c.old, err)
		}
	}
}

// AWS can replace a node after a crash. The writers don't ask AWS where the nodes
// are, so the health check before the next crash has to tell them.
func TestHealthyRemembersWhereTheNodesAre(t *testing.T) {
	p := newPretend()
	target, _ := p.target(t, t.TempDir())
	p.addr["a"] = "127.0.0.1:3"
	if err := target.Healthy(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, err := target.Primary(t.Context()); err != nil || n.Addr != "127.0.0.1:3" {
		t.Errorf("the primary has moved to port 3, and it's looked for at %q: %v", n.Addr, err)
	}
}

func TestSetUpNeedsTheRightDurability(t *testing.T) {
	p := newPretend()
	p.durability = types.EffectiveDurabilityAsync
	target, _ := p.target(t, t.TempDir())
	if err := target.SetUp(t.Context()); err == nil || !strings.Contains(err.Error(), "durability") {
		t.Errorf("a durable group as the valkey setup: %v", err)
	}
	p.durability = ""
	target.setup = setups["valkey-sync"]
	if err := target.SetUp(t.Context()); err == nil || !strings.Contains(err.Error(), "durability") {
		t.Errorf("a group without durability as valkey-sync: %v", err)
	}
}

// stillListed is an AWS that lists the experiment that was just started.
type stillListed struct {
	*pretend
	started time.Time
}

func (l stillListed) ListExperiments(context.Context, *fis.ListExperimentsInput, ...func(*fis.Options)) (*fis.ListExperimentsOutput, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return &fis.ListExperimentsOutput{Experiments: []fistypes.ExperimentSummary{{
		Id:                   aws.String("e1"),
		ExperimentTemplateId: aws.String(l.template),
		CreationTime:         aws.Time(l.started),
		State:                &fistypes.ExperimentState{Status: l.experiment},
	}}}, nil
}

// The tool is stopped just after it started a power cut, and started again. The
// power takes most of a minute to go, so both nodes and the group still look
// fine, and only FIS knows what is coming. If Healthy lets the next run begin,
// the old cut lands in it and passes for that run's own crash.
func TestHealthyWaitsForAPowerCutThatIsStillComing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		dir := t.TempDir()
		_, injectors := p.target(t, dir)
		cut := injectors[core.PowerCut]
		if err := cut.Prepare(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := cut.Fire(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(3*time.Minute, p.complete)

		target, injectors := p.target(t, dir)
		target.aws.fis = stillListed{p, time.Now()}
		if err := target.Healthy(t.Context()); err == nil {
			t.Error("healthy while a power cut is on its way")
		}
		for target.Healthy(t.Context()) != nil {
			time.Sleep(time.Second)
		}
		// AWS says yes to this failover and doesn't do it, so nothing may prove it.
		p.ignore = true
		if note, err := crashOnce(t, injectors[core.Failover]); err == nil {
			t.Errorf("a failover that never happened was proven by the last run's power cut: %q", note)
		}
	})
}

// The same for a failover, which takes AWS 15 to 24 seconds. AWS lists what it was
// asked to do in the group's events, so a new process knows about it too.
func TestHealthyWaitsForAFailoverThatIsStillComing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, dir := newPretend(), t.TempDir()
		_, injectors := p.target(t, dir)
		if _, err := crashOnce(t, injectors[core.Failover]); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Hour)
		target, _ := p.target(t, dir)
		if err := target.Healthy(t.Context()); err != nil {
			t.Fatalf("an hour after the last failover: %v", err)
		}
		if err := injectors[core.Failover].Fire(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(takesOver - time.Second)
		if err := target.Healthy(t.Context()); err == nil || !strings.Contains(err.Error(), "Test Failover API called") {
			t.Errorf("a second before the primary fails over: %v", err)
		}
		time.Sleep(time.Minute)
		if err := target.Healthy(t.Context()); err != nil {
			t.Errorf("a minute later: %v", err)
		}
	})
}

// AWS replaces the old primary after a failover, and the next one should wait for that.
// The node answers as a good replica before then, and AWS calls it available all the
// time. Only that node's own events say when it's done, and the one that does can go
// missing. The failover itself is in the group's events and in those of one of the nodes.
func TestHealthyWaitsUntilAWSIsDoneWithTheOldPrimary(t *testing.T) {
	for _, by := range []string{"the group", "a", "b"} {
		for _, saysSo := range []bool{true, false} {
			synctest.Test(t, func(t *testing.T) {
				p := newPretend()
				_, target, injectors := askStrict(t, p)
				if _, err := crashOnce(t, injectors[core.Failover]); err != nil {
					t.Fatal(err)
				}
				const over = "Failover from master node a to replica node b completed"
				if by == "the group" {
					p.log(over)
				} else {
					p.logNode(by, over)
				}
				busy := func() {
					if err := target.Healthy(t.Context()); err == nil || !strings.Contains(err.Error(), "AWS isn't done") {
						t.Errorf("%s logged the failover, and AWS is still replacing the old primary: %v", by, err)
					}
				}
				time.Sleep(2 * time.Minute)
				busy()
				p.logNode("a", "Recovering cache nodes 0001")
				time.Sleep(11 * time.Minute) // after a power cut it's about 13 in all
				busy()
				if saysSo {
					p.logNode("a", "Finished recovery for cache nodes 0001")
				} else {
					time.Sleep(5 * time.Minute)
				}
				if err := target.Healthy(t.Context()); err != nil {
					t.Errorf("%s logged the failover, AWS said that it's done: %v. Healthy says %v", by, saysSo, err)
				}
			})
		}
	}
}

// The power goes most of a minute after FIS is asked, and until the experiment is
// over the next crash would land in it. An answer that says nothing about the last
// one, because it's on the second page or there's no answer at all, isn't a yes.
func TestHealthyWaitsUntilThePowerCutIsOver(t *testing.T) {
	cut := func(s fistypes.ExperimentStatus) fistypes.ExperimentSummary {
		return fistypes.ExperimentSummary{ExperimentTemplateId: aws.String("cut-zone-1"), State: &fistypes.ExperimentState{Status: s}}
	}
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		target, _ := p.target(t, t.TempDir())
		for status, ready := range map[fistypes.ExperimentStatus]bool{
			fistypes.ExperimentStatusPending:    false,
			fistypes.ExperimentStatusInitiating: false,
			fistypes.ExperimentStatusRunning:    false,
			fistypes.ExperimentStatusStopping:   false,
			fistypes.ExperimentStatusCompleted:  true,
			fistypes.ExperimentStatusStopped:    true,
			fistypes.ExperimentStatusFailed:     true,
			fistypes.ExperimentStatusCancelled:  true,
		} {
			p.earlier = []fistypes.ExperimentSummary{cut(fistypes.ExperimentStatusCompleted), cut(status)}
			if err := target.Healthy(t.Context()); (err == nil) != ready {
				t.Errorf("the last power cut is %s, and Healthy says %v", status, err)
			}
		}
		target.aws.fis = &strict{pretend: p, down: errors.New("too many requests")}
		if err := target.Healthy(t.Context()); err == nil {
			t.Error("healthy, although FIS didn't say whether a power cut is on its way")
		}
	})
}

func TestHealthyDoesNotWaitForANeighboursPowerCut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newPretend()
		p.template = "cut-another-cluster"
		target, _ := p.target(t, t.TempDir())
		target.aws.fis = stillListed{p, time.Now()}
		if err := target.Healthy(t.Context()); err != nil {
			t.Error(err)
		}
	})
}
