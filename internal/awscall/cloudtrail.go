package awscall

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
)

// Trail is the part of the CloudTrail API that's used, so tests can pretend.
type Trail interface {
	LookupEvents(context.Context, *cloudtrail.LookupEventsInput, ...func(*cloudtrail.Options)) (*cloudtrail.LookupEventsOutput, error)
}

// Since asks AWS's own record of API calls when a command was used, such as
// TestFailover of elasticache.amazonaws.com. It also knows about calls made by another
// computer, or by a server that has since been destroyed. Refused calls don't count.
func Since(ctx context.Context, trail Trail, service, command string, since time.Time) ([]time.Time, error) {
	pages := cloudtrail.NewLookupEventsPaginator(trail, &cloudtrail.LookupEventsInput{
		StartTime: aws.Time(since),
		LookupAttributes: []types.LookupAttribute{{
			AttributeKey:   types.LookupAttributeKeyEventName,
			AttributeValue: aws.String(command),
		}},
	})
	var found []time.Time
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("asking CloudTrail about earlier failovers: %w", err)
		}
		for _, e := range page.Events {
			var detail struct {
				ErrorCode string `json:"errorCode"`
			}
			// If the detail can't be read, the call counts.
			_ = json.Unmarshal([]byte(aws.ToString(e.CloudTrailEvent)), &detail)
			if aws.ToString(e.EventSource) == service && detail.ErrorCode == "" && e.EventTime != nil {
				found = append(found, *e.EventTime)
			}
		}
	}
	return found, nil
}
