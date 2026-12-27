//go:build docker

package runner_test

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A change in server/ replaces the server, and the bucket stays. The new one has
// an empty disk, so without the earlier runs the same command would start at 1
// again there, and make every finished run a second time.
func TestANewServerKeepsEarlierRuns(t *testing.T) {
	first, second := boot(t), boot(t)
	first.batch(2)
	earlier := first.copied()
	if len(earlier) != 2 {
		t.Fatalf("the first server should leave 2 logs, not %q", earlier)
	}

	docker(t, "cp", first.runs(), second.id+":/srv/s3/logs/runs")
	second.batch(4)
	logs := second.copied()
	used := map[string]bool{}
	for _, log := range logs {
		run, _, _ := strings.Cut(log, " ")
		if used[run] {
			t.Errorf("two runs are called %s, which faultline report refuses", run)
		}
		used[run] = true
	}
	for _, log := range earlier {
		if !slices.Contains(logs, log) {
			t.Errorf("the log of %s is gone, what's left is %q", log, logs)
		}
	}
}

// faultline counts the runs on the disk to see how many are left to do. So when the
// earlier ones can't be copied back, a new server has to refuse the batch: it would
// pay for every crash a second time and number them from 1 again.
func TestABatchNeedsTheEarlierRunsFirst(t *testing.T) {
	s := boot(t)
	s.sh(`cd /usr/local/bin && mv aws aws-that-works && cat >aws <<'END'
#!/bin/bash
# S3 gives out the binary and refuses the rest.
[[ $* != *"sync s3://"* ]] || { echo "AccessDenied" >&2; exit 1; }
exec aws-that-works "$@"
END
chmod +x aws`)
	s.fails("faultline-start main --target fake")
	s.fails("systemctl is-active batch-main")
}

// batch gives the command from the README until there are count runs, with a
// faultline that counts them, and waits for the copy at the end.
func (s *server) batch(count int) {
	s.t.Helper()
	docker(s.t, "cp", "testdata/counting", s.id+":/srv/s3/logs/bin/faultline")
	s.sh("cd /srv/s3/logs/bin && sha256sum faultline >faultline.sha256")
	s.sh(fmt.Sprintf("faultline-start main --target fake --count %d", count))
	s.waitFor(time.Minute, "[[ $(systemctl is-active batch-main) == inactive ]]")
}

// runs is a folder with everything that the server copied to the bucket.
func (s *server) runs() string {
	s.t.Helper()
	folder := filepath.Join(s.t.TempDir(), "runs")
	docker(s.t, "cp", s.id+":/srv/s3/logs/runs", folder)
	return folder
}

// copied reads the logs in the bucket. Each is one line, such as "run-0001 on
// 5f2c81d0a7b3".
func (s *server) copied() []string {
	s.t.Helper()
	out, err := exec.Command("grep", "-rh", "^run-", s.runs()).Output()
	if err != nil {
		s.t.Fatalf("no logs in the bucket: %v", err)
	}
	logs := strings.Split(strings.TrimSpace(string(out)), "\n")
	slices.Sort(logs)
	return logs
}
