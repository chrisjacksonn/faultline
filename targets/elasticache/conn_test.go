package elasticache

import "testing"

func TestParseState(t *testing.T) {
	info := "cluster_state:ok\r\ncluster_my_epoch:7\r\ncluster_size:1\r\n"
	for name, c := range map[string]struct {
		role []any
		want state
	}{
		"primary":   {[]any{"master", int64(10), []any{}}, state{primary: true, epoch: 7}},
		"replica":   {[]any{"slave", "10.0.0.1", int64(6379), "connected", int64(10)}, state{linkUp: true, epoch: 7}},
		"link down": {[]any{"slave", "10.0.0.1", int64(6379), "sync", int64(-1)}, state{epoch: 7}},
	} {
		if got, err := parseState(c.role, info); err != nil || got != c.want {
			t.Errorf("%s: got %+v, %v", name, got, err)
		}
	}
	if _, err := parseState([]any{"master"}, "cluster_state:ok"); err == nil {
		t.Error("CLUSTER INFO without an epoch was accepted")
	}
}
