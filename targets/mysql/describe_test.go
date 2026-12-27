package mysql

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// The table only has the price of gp3, and another kind of disk mustn't be
// given that price.
func TestNoPriceForAnotherKindOfDisk(t *testing.T) {
	p := newPretend()
	p.inst.StorageType = aws.String("io2")
	info := core.Info{Settings: map[string]string{}}
	if err := p.target().describeInstance(t.Context(), &info); err == nil {
		t.Errorf("an io2 disk costs $%.4f an hour, the price of gp3", info.Price.PerHour)
	}
}
