package elasticache

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/fis"
	"github.com/aws/aws-sdk-go-v2/service/fis/types"

	"github.com/chrisjacksonn/faultline/internal/awscall"
	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/limit"
	"github.com/chrisjacksonn/faultline/internal/redispair"
)

const (
	// FIS allows this many replication groups to be hit in a day, for the account
	// and region.
	powerCutsADay = 20
	// Sometimes FIS won't take a cluster that AWS lists as available, so ask again.
	powerCutTries = 3
	// Somebody else measured up to 17 seconds until FIS says so, and it calls the experiment
	// running until then. The power goes later than this.
	noTargetBy = 25 * time.Second
)

// powercut takes the power away from the zone that the primary is in.
type powercut struct {
	t        *Target
	count    *limit.File
	old      redispair.Node
	template string
	fired    time.Time // when AWS was asked first
	last     time.Time // and when it was asked last
	tries    int
	id       string // of the last try's experiment, empty if AWS's answer got lost
}

func newPowercut(t *Target) *powercut {
	name := "elasticache-power-cut-" + t.cfg.Region
	return &powercut{t: t, count: limit.New(t.cfg.StateDir, name, powerCutsADay)}
}

func (p *powercut) Prepare(ctx context.Context) error {
	found, err := experimentsSince(ctx, p.t.aws.fis, time.Now().Add(-24*time.Hour))
	if err != nil {
		return fmt.Errorf("asking FIS about earlier experiments: %w", err)
	}
	if err := p.count.Merge(found); err != nil {
		return err
	}
	if err := p.count.Check(time.Now()); err != nil {
		return err
	}
	if p.old, err = p.t.Primary(ctx); err != nil {
		return err
	}
	// The primary moves after every crash, and there is one template for each
	// zone, so pick the one for where it is now.
	p.template = p.t.cfg.IDs["template-"+p.old.Zone]
	if p.template == "" {
		return fmt.Errorf("there's no FIS template for zone %q, where the primary is", p.old.Zone)
	}
	return nil
}

// powerCutUnderway returns an error if a power cut on this group hasn't finished.
// The power goes most of a minute after the start, so until then everything else
// looks fine, also to a new process that knows nothing about the experiment.
func (t *Target) powerCutUnderway(ctx context.Context) error {
	ours := map[string]bool{}
	for name, id := range t.cfg.IDs {
		if strings.HasPrefix(name, "template-") {
			ours[id] = true
		}
	}
	in := &fis.ListExperimentsInput{}
	for {
		out, err := t.aws.fis.ListExperiments(ctx, in)
		if err != nil {
			return fmt.Errorf("asking FIS about running experiments: %w", err)
		}
		for _, e := range out.Experiments {
			if e.State == nil || !ours[aws.ToString(e.ExperimentTemplateId)] {
				continue
			}
			switch e.State.Status {
			case types.ExperimentStatusPending, types.ExperimentStatusInitiating,
				types.ExperimentStatusRunning, types.ExperimentStatusStopping:
				return fmt.Errorf("waiting for a power cut, its experiment is still %s", e.State.Status)
			}
		}
		if out.NextToken == nil {
			return nil
		}
		in.NextToken = out.NextToken
	}
}

// experimentsSince returns when experiments were created. That counts ones that
// aren't power cuts too, which only makes it stop early.
func experimentsSince(ctx context.Context, api fisAPI, since time.Time) ([]time.Time, error) {
	var found []time.Time
	in := &fis.ListExperimentsInput{}
	for {
		out, err := api.ListExperiments(ctx, in)
		if err != nil {
			return nil, err
		}
		for _, e := range out.Experiments {
			if e.CreationTime != nil && e.CreationTime.After(since) {
				found = append(found, *e.CreationTime)
			}
		}
		if out.NextToken == nil {
			return found, nil
		}
		in.NextToken = out.NextToken
	}
}

func (p *powercut) Fire(ctx context.Context) error {
	p.fired, p.tries = time.Now(), 0
	return p.start(ctx)
}

// start asks FIS to cut the power, after counting it.
func (p *powercut) start(ctx context.Context) error {
	p.last, p.tries, p.id = time.Now(), p.tries+1, ""
	if err := p.count.Use(p.last); err != nil {
		return err
	}
	out, err := p.t.aws.fis.StartExperiment(ctx, &fis.StartExperimentInput{ExperimentTemplateId: &p.template},
		func(o *fis.Options) { o.Retryer = aws.NopRetryer{} })
	if err == nil && out.Experiment != nil {
		p.id = aws.ToString(out.Experiment.Id)
	}
	if err = awscall.Refused(err); err == nil {
		return nil
	}
	_ = p.count.GiveBack(p.last) // as for a failover
	var tooMany *types.ServiceQuotaExceededException
	if errors.As(err, &tooMany) {
		return fmt.Errorf("%w: %w", core.ErrLimit, err)
	}
	return err
}

// Proof waits for the other node to take over. What the experiment says about
// itself proves nothing, because the power goes some time after it starts, and
// an experiment that only hits the replica completes too.
func (p *powercut) Proof(ctx context.Context) (string, error) {
	// The power takes most of a minute to go. If the other node is already the
	// primary, it took over for some other reason and the cut will miss it.
	if n, err := p.t.Successor(ctx, p.old); err == nil {
		return "", fmt.Errorf("the primary moved from node %s to node %s before the power could go", p.old.Name, n.Name)
	}
	now, err := p.t.waitForPromotion(ctx, p.old, p.failed)
	if err != nil {
		return "", err
	}
	// The first look can come too soon to catch a primary that failed by itself. If FIS
	// hasn't started the cut even now, or has found nothing to cut, something else moved it.
	s := p.state(ctx)
	if s != nil && s.Status == types.ExperimentStatusRunning {
		if err := core.Sleep(ctx, noTargetBy-time.Since(p.last)); err != nil {
			return "", err
		}
		s = p.state(ctx)
	}
	if s != nil && (s.Status == types.ExperimentStatusPending || s.Status == types.ExperimentStatusInitiating || why(s) == noTarget) {
		return "", fmt.Errorf("the primary moved from node %s to node %s by itself, and the FIS experiment is %s",
			p.old.Name, now.Name, s.Status)
	}
	try := redispair.OnTry(p.tries, p.last.Sub(p.fired), "FIS hadn't taken the cluster as its target before")
	return fmt.Sprintf("the power was cut in zone %s%s, and the primary moved from node %s to node %s%s",
		p.old.Zone, try, p.old.Name, now.Name, p.t.evidence(ctx, p.fired)), nil
}

// state returns what FIS says about the experiment, or nil if there's no finding
// out. Then only the database can tell.
func (p *powercut) state(ctx context.Context) *types.ExperimentState {
	if p.id == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	out, err := p.t.aws.fis.GetExperiment(ctx, &fis.GetExperimentInput{Id: &p.id})
	if err != nil || out.Experiment == nil {
		return nil
	}
	return out.Experiment.State
}

// failed returns an error if the experiment ended without doing its job and there's no
// point in asking for another one.
func (p *powercut) failed(ctx context.Context) error {
	state := p.state(ctx)
	if state == nil {
		return nil // keep watching the database
	}
	if state.Status != types.ExperimentStatusFailed && state.Status != types.ExperimentStatusCancelled {
		return nil
	}
	code := why(state)
	if code == "QuotaExceededFailure" {
		return fmt.Errorf("%w: FIS turned the experiment down", core.ErrLimit)
	}
	if code == noTarget && p.tries < powerCutTries {
		return p.t.Again(ctx, p.old, p.fired, p.start)
	}
	return fmt.Errorf("the FIS experiment %s without the primary moving: %s", state.Status, code)
}

// noTarget is what FIS says when it finds no target, also at the start of the cut itself.
// So nothing was cut, and trying again can't crash the cluster twice.
const noTarget = "InvalidTarget"

// why returns the code of what went wrong in an experiment. The rest of the error holds the
// account number.
func why(s *types.ExperimentState) string {
	if s.Error == nil {
		return ""
	}
	return aws.ToString(s.Error.Code)
}
