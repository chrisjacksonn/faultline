// The cleanup Lambda. EventBridge calls it every 15 minutes, and it deletes
// every stack that is past its deadline.
package main

import (
	"context"
	"os"

	"github.com/aws/aws-lambda-go/lambda"

	"github.com/chrisjacksonn/faultline/infra/cleanup"
)

func main() {
	lambda.Start(func(ctx context.Context) error {
		// An error marks the call as failed, which is what shows up in the
		// function's error count. It's also in the log.
		return cleanup.DeleteExpired(ctx, os.Getenv("AWS_REGION"), os.Stdout)
	})
}
