package docdb

import (
	"errors"
	"testing"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

func TestOnlyAClearYesIsConfirmed(t *testing.T) {
	yes := func(matched, upserted int64) *mongo.UpdateResult {
		return &mongo.UpdateResult{Acknowledged: true, MatchedCount: matched, UpsertedCount: upserted}
	}
	for name, c := range map[string]struct {
		res  *mongo.UpdateResult
		err  error
		want bool
	}{
		"replaced":         {res: yes(1, 0), want: true},
		"created":          {res: yes(0, 1), want: true},
		"an error":         {res: yes(1, 0), err: errors.New("write concern timed out")},
		"not acknowledged": {res: &mongo.UpdateResult{MatchedCount: 1}},
		"nothing changed":  {res: yes(0, 0)},
		"two documents":    {res: yes(2, 0)},
	} {
		if got := confirmed(c.res, c.err) == nil; got != c.want {
			t.Errorf("%s: confirmed is %v, want %v", name, got, c.want)
		}
	}
}
