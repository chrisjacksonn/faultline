package runner_test

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Every session has a new bucket, and its runs are numbered from 1 again. Copied
// to the folder of the session before, they replace its logs, and then there's
// nothing left for faultline report to refuse.
func TestTheCopyCommandKeepsBucketsApart(t *testing.T) {
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	command := regexp.MustCompile(`aws s3 sync s3://BUCKET/runs (\S+)`).FindSubmatch(readme)
	if command == nil {
		t.Fatal("the README has to say how to copy the logs to a laptop")
	}
	if folder := string(command[1]); !strings.Contains(folder, "BUCKET") {
		t.Errorf("the logs of every bucket go to %s", folder)
	}
}
