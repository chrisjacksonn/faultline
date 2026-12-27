//go:build docker

// Package runner_test tries out what goes on the runner, in an Amazon Linux 2023
// container with a pretend aws command. The Terraform tests are in tests/.
package runner_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var shellScripts = []string{"server/faultline-fetch", "server/faultline-start", "server/faultline-sync", "testdata/aws", "testdata/counting", "testdata/faultline", "testdata/stopping"}

func TestShellcheck(t *testing.T) {
	for _, script := range shellScripts {
		docker(t, "run", "--rm", "-v", abs(t, script)+":/script:ro", "koalaman/shellcheck:stable", "/script")
	}
}

func TestServer(t *testing.T) {
	s := boot(t)

	// A batch starts and keeps running after the command that started it is gone.
	s.sh("faultline-start main --target fake --count 2")
	s.sh("faultline-start other --target fake --count 2")
	// The command in the README for watching.
	s.waitFor(10*time.Second, "journalctl -u 'batch-*' -n 20 --no-pager | grep 'main: 1 of 2 done'")
	s.sh("systemctl is-active batch-main batch-other")
	args := s.sh("journalctl -u batch-main -o cat")
	want := "us-east-2 run --target fake --count 2 --config ssm:/faultline/test/main --out /var/lib/faultline/main --state /var/lib/faultline/state"
	if !strings.Contains(args, want) {
		t.Errorf("faultline should get the region and these arguments:\n%s\nits output was:\n%s", want, args)
	}
	s.fails("faultline-start main --target fake")

	// Finished files are copied within a minute, and nothing else is.
	s.waitFor(time.Minute, "test -f /srv/s3/logs/runs/main/results/batch/run-1.json")
	got := s.sh("cd /srv/s3/logs/runs/main && find . -type f | sort")
	if want := "./logs/run-1.jsonl.gz\n./results/batch/run-1.json\n"; got != want {
		t.Errorf("copied while the batch was running:\n%swant:\n%s", got, want)
	}
	// And there's a next round within a minute, because a batch can take hours.
	s.waitFor(time.Minute, "systemctl list-timers faultline-sync.timer | grep -E 'UTC [0-9]+s left'")

	// The end of a batch copies the rest, without waiting for the timer.
	s.sh("systemctl stop faultline-sync.timer && touch /tmp/finish-main")
	s.waitFor(10*time.Second, "test -f /srv/s3/logs/runs/main/logs/run-2.jsonl.gz")
	s.waitFor(10*time.Second, "! systemctl is-active batch-main")
	s.sh("zcat /srv/s3/logs/runs/main/logs/run-2.jsonl.gz | grep run-2")

	// A download with the wrong checksum starts nothing and keeps the old binary.
	s.sh("echo broken >>/srv/s3/logs/bin/faultline")
	s.fails("faultline-start main --target fake")
	s.fails("systemctl is-active batch-main")
	s.fails("grep broken /usr/local/bin/faultline")

	// A new binary is picked up by the next batch.
	s.sh("echo '# new' >>/srv/s3/logs/bin/faultline && cd /srv/s3/logs/bin && sha256sum faultline >faultline.sha256")
	s.sh("rm /tmp/finish-main && faultline-start main --target fake")
	s.sh("grep '# new' /usr/local/bin/faultline")

	// A restart of the server doesn't start a batch again, but copying goes on.
	docker(t, "restart", "--time", "20", s.id)
	s.waitFor(30*time.Second, "systemctl is-active faultline-sync.timer")
	s.fails("systemctl is-active batch-main")
	s.fails("systemctl is-active batch-other")
}

type server struct {
	t  *testing.T
	id string
}

// boot starts a server and does what user data does on the real one.
func boot(t *testing.T) *server {
	t.Helper()
	// Cached after the first time.
	docker(t, "build", "-q", "-t", "faultline-runner-test", "testdata")
	id := strings.TrimSpace(docker(t, "run", "-d",
		"-e", "container=docker", "--security-opt", "writable-cgroups=true", "--tmpfs", "/run", "--tmpfs", "/tmp",
		"faultline-runner-test"))
	t.Cleanup(func() { docker(t, "rm", "-f", id) })
	s := &server{t, id}

	for _, file := range []string{"faultline-fetch", "faultline-start", "faultline-sync"} {
		docker(t, "cp", "server/"+file, id+":/usr/local/bin/"+file)
	}
	for _, file := range []string{"faultline-sync.service", "faultline-sync.timer"} {
		docker(t, "cp", "server/"+file, id+":/etc/systemd/system/"+file)
	}
	docker(t, "cp", "testdata/aws", id+":/usr/local/bin/aws")
	s.waitFor(30*time.Second, "systemctl list-units >/dev/null")
	s.sh("printf 'STACK=test\\nBUCKET=logs\\nAWS_REGION=us-east-2\\n' >/etc/faultline.env")
	s.sh("mkdir -p /srv/s3/logs/bin /var/lib/faultline")
	docker(t, "cp", "testdata/faultline", id+":/srv/s3/logs/bin/faultline")
	s.sh("cd /srv/s3/logs/bin && sha256sum faultline >faultline.sha256")
	s.sh("systemctl daemon-reload && systemctl enable --now faultline-sync.timer")
	return s
}

func (s *server) try(script string) (string, error) {
	out, err := exec.Command("docker", "exec", s.id, "bash", "-c", script).CombinedOutput()
	return string(out), err
}

// sh runs a script on the server, which has to work.
func (s *server) sh(script string) string {
	s.t.Helper()
	out, err := s.try(script)
	if err != nil {
		s.t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return out
}

func (s *server) fails(script string) {
	s.t.Helper()
	if out, err := s.try(script); err == nil {
		s.t.Fatalf("%s should have failed:\n%s", script, out)
	}
}

func (s *server) waitFor(limit time.Duration, script string) {
	s.t.Helper()
	deadline := time.Now().Add(limit)
	for {
		out, err := s.try(script)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			log, _ := s.try("journalctl -n 40 --no-pager")
			s.t.Fatalf("%s didn't work within %s: %s\n%s", script, limit, out, log)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func abs(t *testing.T, path string) string {
	t.Helper()
	p, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func docker(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("docker", args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s%s", strings.Join(args, " "), err, out, stderr.String())
	}
	return string(out)
}
