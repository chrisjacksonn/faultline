//go:build docker

package runner_test

import (
	"testing"
	"time"
)

// The README says that the command's output says if the batch didn't start. The
// checksum can't tell that a binary was built for another kind of computer.
func TestABinaryThatCannotRunIsNoticed(t *testing.T) {
	s := boot(t)
	s.sh(`cd /srv/s3/logs/bin && printf '\xcf\xfa\xed\xfe for a Mac' >faultline && sha256sum faultline >faultline.sha256`)
	s.fails("faultline-start main --target fake --count 1")
}

// A batch also ends with an error when AWS allows no more crashes today. The same
// command has to work tomorrow.
func TestABatchThatFailedCanBeStartedAgain(t *testing.T) {
	s := boot(t)
	s.batch(1)
	s.sh("faultline-start main --target fake --count none")
	s.waitFor(time.Minute, "journalctl -u batch-main | grep 'Failed with result'")
	s.batch(2)
	s.sh("test -f /srv/s3/logs/runs/main/logs/run-0002.jsonl.gz")
}
