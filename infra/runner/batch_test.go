//go:build docker

package runner_test

import "testing"

// The README says that the command's output says if the batch didn't start. The
// checksum can't tell that a binary was built for another kind of computer.
func TestABinaryThatCannotRunIsNoticed(t *testing.T) {
	s := boot(t)
	s.sh(`cd /srv/s3/logs/bin && printf '\xcf\xfa\xed\xfe for a Mac' >faultline && sha256sum faultline >faultline.sha256`)
	s.fails("faultline-start main --target fake --count 1")
}
