package memorydb

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail/types"
)

// cloudTrail is the part of the CloudTrail API that's used, so tests can pretend.
type cloudTrail interface {
	LookupEvents(context.Context, *cloudtrail.LookupEventsInput, ...func(*cloudtrail.Options)) (*cloudtrail.LookupEventsOutput, error)
}

// failoversSince asks AWS's own record of API calls when FailoverShard was used.
// It also knows about calls made by another computer, or by a server that has
// since been destroyed. Refused calls don't count.
func failoversSince(ctx context.Context, trail cloudTrail, since time.Time) ([]time.Time, error) {
	pages := cloudtrail.NewLookupEventsPaginator(trail, &cloudtrail.LookupEventsInput{
		StartTime: aws.Time(since),
		LookupAttributes: []types.LookupAttribute{{
			AttributeKey:   types.LookupAttributeKeyEventName,
			AttributeValue: aws.String("FailoverShard"),
		}},
	})
	var found []time.Time
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("looking up earlier failovers in CloudTrail: %w", err)
		}
		for _, e := range page.Events {
			var detail struct {
				ErrorCode string `json:"errorCode"`
			}
			// If the detail can't be read, the call counts.
			_ = json.Unmarshal([]byte(aws.ToString(e.CloudTrailEvent)), &detail)
			if aws.ToString(e.EventSource) == "memorydb.amazonaws.com" && detail.ErrorCode == "" {
				found = append(found, aws.ToTime(e.EventTime))
			}
		}
	}
	return found, nil
}
