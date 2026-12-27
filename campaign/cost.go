package campaign

import (
	"context"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// pricedRegions are where the targets' list prices are from. They're the same in both.
var pricedRegions = []string{"us-east-1", "us-east-2"}

// cost estimates one run from list prices: the time the stack was up for it, the
// writes it sent, and the crash command, if that type costs money.
func cost(r core.Result, took time.Duration, crashed bool) float64 {
	p := r.Run.Info.Price
	usd := p.PerHour*max(took, 0).Hours() + p.PerMillionWrite*float64(r.Sent)/1e6
	if crashed {
		usd += p.PerCrash[r.Run.Crash]
	}
	return usd
}

// sent notes whether a run's crash command was accepted, because AWS only bills
// for a crash that it ran.
type sent struct {
	core.Injector
	accepted bool
}

func (s *sent) Fire(ctx context.Context) error {
	err := s.Injector.Fire(ctx)
	s.accepted = err == nil
	return err
}
