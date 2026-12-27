package runner_test

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// terraform test can check what a resource looks like, but not that some other
// resource doesn't exist. So this reads the files.
func TestNothingElseOpensTheNetwork(t *testing.T) {
	files, err := filepath.Glob("*.tf")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Terraform here: %v", err)
	}
	var all []byte
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, b...)
	}

	for _, c := range []struct {
		pattern string
		want    int
		why     string
	}{
		{`"aws_nat_gateway"`, 0, "there's no NAT gateway"},
		{`"aws_vpc_security_group_ingress_rule"`, 1, "the one way in is from the runner to the database"},
		{`"aws_security_group_rule"`, 0, "rules are only written one way, so that none is missed"},
		{`(?m)^\s*ingress\b`, 0, "no security group has a rule of its own"},
		{`"aws_route_table_association"`, 1, "only the runner's subnet has a route to the internet"},
		{`"aws_main_route_table_association"`, 0, "the database subnets use the main route table, which stays local"},
	} {
		if got := len(regexp.MustCompile(c.pattern).FindAll(all, -1)); got != c.want {
			t.Errorf("%s appears %d times, want %d: %s", c.pattern, got, c.want, c.why)
		}
	}
}
