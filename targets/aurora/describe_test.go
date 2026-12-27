package aurora

import (
	"maps"
	"math"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
	"github.com/chrisjacksonn/faultline/internal/targettest"
)

func TestDescribeCluster(t *testing.T) {
	db := &target{cfg: core.Config{IDs: map[string]string{"cluster": "faultline"}}, rds: &pretendRDS{writer: "aurora-1"}}
	info, err := db.describeCluster(t.Context(), core.Info{Settings: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	targettest.Promised(t, info)
	if info.Size != "2 x db.t4g.medium" {
		t.Errorf("size %q", info.Size)
	}
	// Two instances at 0.073 and the runner at 0.024.
	if math.Abs(info.Price.PerHour-0.170) > 1e-9 || info.Price.PerMillionWrite != 0.20 {
		t.Errorf("price %+v", info.Price)
	}
	want := map[string]string{"storage": "aurora standard", "backup_retention_days": "1", "two_zones": "true"}
	if !maps.Equal(info.Settings, want) {
		t.Errorf("settings %v", info.Settings)
	}
}
