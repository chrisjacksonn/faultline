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
	command := regexp.MustCompile(`aws s3 sync s3://BUCKET/runs (\S+)`).FindStringSubmatch(readme(t))
	if command == nil {
		t.Fatal("the README has to say how to copy the logs to a laptop")
	}
	if folder := command[1]; !strings.Contains(folder, "BUCKET") {
		t.Errorf("the logs of every bucket go to %s", folder)
	}
}

// Each of these costs time in a first session, and nothing else in this folder
// says it before it happens.
func TestTheREADMEWarnsAboutTheFirstSession(t *testing.T) {
	readme := readme(t)
	for _, warning := range []string{
		"Session Manager plugin",         // start-session doesn't work without it
		"The cleanup deletes it as well", // the bucket, also without terraform destroy
		"5 VPCs",                         // every stack makes one
	} {
		if !strings.Contains(readme, warning) {
			t.Errorf("the README doesn't mention %q", warning)
		}
	}
}

func readme(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
