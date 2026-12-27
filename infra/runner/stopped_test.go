package runner_test

import (
	"regexp"
	"testing"
)

// A stopped server gives up its public address. Terraform then reads that it has
// none, and if server.tf asks for one, the next apply deletes the server and its
// disk. Terraform's mocked provider can't stop a server, so this reads the file.
func TestAStoppedServerIsNotReplaced(t *testing.T) {
	server := terraform(t, "server.tf")
	asks := regexp.MustCompile(`(?m)^\s*associate_public_ip_address\s*=\s*true`).MatchString(server)
	ignored := regexp.MustCompile(`(?s)ignore_changes\s*=\s*(all\b|\[.*?\])`).FindString(server)
	if asks && !regexp.MustCompile(`\b(all|associate_public_ip_address)\b`).MatchString(ignored) {
		t.Errorf("the next apply replaces a server that's stopped: %q", ignored)
	}
}
