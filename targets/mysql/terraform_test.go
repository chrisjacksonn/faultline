package mysql

import (
	"fmt"
	"os"
	"regexp"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// The cleanup finds a forgotten stack by these tags, and without them it would
// cost money for as long as nobody looks. Terraform's own tests can't see them,
// because they replace the provider that adds them.
func TestTerraformTagsEverything(t *testing.T) {
	text, err := os.ReadFile("terraform/versions.tf")
	if err != nil {
		t.Fatal(err)
	}
	tags := regexp.MustCompile(`(?s)provider "aws" \{\s*default_tags \{\s*tags = \{(.*?)\n\s*\}`).FindSubmatch(text)
	if tags == nil {
		t.Fatal("the provider has no default tags")
	}
	for name, want := range map[string]string{
		core.TagProject:     `"` + core.ProjectName + `"`,
		core.TagStack:       "var.stack",
		core.TagDeleteAfter: fmt.Sprintf(`timeadd(plantimestamp(), "%.0fh")`, core.CleanupAfter.Hours()),
	} {
		line := regexp.MustCompile(`(?m)^\s*` + name + `\s*=\s*` + regexp.QuoteMeta(want) + `$`)
		if !line.Match(tags[1]) {
			t.Errorf("no tag %s = %s", name, want)
		}
	}
}
