package cleanup

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/fis"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
)

func init() {
	for name, k := range map[string]kind{
		// The server writes to the bucket and the log groups, so they come after
		// it. A group that it makes again is found by the next pass.
		"s3:bucket": {orderStorage, deleteBucket},
		"ssm:parameter": {orderStorage, func(c *clients, ctx context.Context, r resource) error {
			_, err := c.ssm.DeleteParameter(ctx, &ssm.DeleteParameterInput{Name: aws.String(r.id)})
			return err
		}},
		"logs:log-group": {orderStorage, func(c *clients, ctx context.Context, r resource) error {
			_, err := c.logs.DeleteLogGroup(ctx, &cloudwatchlogs.DeleteLogGroupInput{LogGroupName: aws.String(r.id)})
			return err
		}},
		"fis:experiment-template": {orderStorage, func(c *clients, ctx context.Context, r resource) error {
			_, err := c.fis.DeleteExperimentTemplate(ctx, &fis.DeleteExperimentTemplateInput{Id: aws.String(r.id)})
			return err
		}},
	} {
		kinds[name] = k
	}
}

// Only an empty bucket can be deleted, and a bucket that keeps versions isn't
// empty until every version and delete marker is gone.
func deleteBucket(c *clients, ctx context.Context, r resource) error {
	in := &s3.ListObjectVersionsInput{Bucket: aws.String(r.id)}
	for {
		page, err := c.s3.ListObjectVersions(ctx, in)
		if err != nil {
			return err
		}
		var objects []s3types.ObjectIdentifier
		for _, v := range page.Versions {
			objects = append(objects, s3types.ObjectIdentifier{Key: v.Key, VersionId: v.VersionId})
		}
		for _, m := range page.DeleteMarkers {
			objects = append(objects, s3types.ObjectIdentifier{Key: m.Key, VersionId: m.VersionId})
		}
		if len(objects) > 0 { // a page is at most 1,000, as is one delete
			out, err := c.s3.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: in.Bucket, Delete: &s3types.Delete{Objects: objects, Quiet: aws.Bool(true)}})
			if err != nil {
				return err
			}
			// The call succeeds even when some of them weren't deleted.
			if len(out.Errors) > 0 {
				return fmt.Errorf("couldn't delete %d objects, the first: %s", len(out.Errors), aws.ToString(out.Errors[0].Message))
			}
		}
		if !aws.ToBool(page.IsTruncated) {
			break
		}
		in.KeyMarker, in.VersionIdMarker = page.NextKeyMarker, page.NextVersionIdMarker
	}
	_, err := c.s3.DeleteBucket(ctx, &s3.DeleteBucketInput{Bucket: in.Bucket})
	return err
}
