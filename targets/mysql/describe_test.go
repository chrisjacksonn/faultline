package mysql

import (
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Faultline crashes with a reboot with failover while it's writing, which AWS
// advises against. A result that quotes the promise has to quote that too.
func TestThePromiseComesWithAWSsWarning(t *testing.T) {
	p := newPretend()
	info := core.Info{Settings: map[string]string{}}
	if err := p.target().describeInstance(t.Context(), &info); err != nil {
		t.Fatal(err)
	}
	for _, words := range []string{"zero data loss", "we recommend stopping transactions on your DB instance before rebooting with a failover"} {
		if !strings.Contains(info.Promise.Words, words) {
			t.Errorf("the promise doesn't say %q: %s", words, info.Promise.Words)
		}
	}
}

// AWS promises to keep what this database confirmed. Without that, a report on a
// lost write would say that nobody ever promised to keep it.
func TestAWSPromisesToKeepConfirmedWrites(t *testing.T) {
	info := core.Info{Settings: map[string]string{}}
	if err := newPretend().target().describeInstance(t.Context(), &info); err != nil {
		t.Fatal(err)
	}
	if !info.Promise.Kept {
		t.Errorf("got %+v", info.Promise)
	}
}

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
