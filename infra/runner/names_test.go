package runner_test

import (
	"regexp"
	"strings"
	"testing"
)

// The README's first command starts a batch on main. ElastiCache's cluster has
// another name when it's the only one, and there that command gives up at once.
func TestTheREADMEKnowsTheNameOfASingleDatabase(t *testing.T) {
	clusters := regexp.MustCompile(`default\s+= \{ "?([a-z0-9-]+)"? = "[a-z-]+" \}`).FindStringSubmatch(terraform(t, "../../targets/elasticache/terraform/variables.tf"))
	if clusters == nil {
		t.Fatal("ElastiCache's folder doesn't name one cluster any more, so look at the README again")
	}
	if name := clusters[1]; name != "main" && strings.Contains(readme(t), "`main` if there's one") {
		t.Errorf("the README says a single database is called main, and ElastiCache's is called %s", name)
	}
}
