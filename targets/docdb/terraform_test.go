package docdb

import (
	"os"
	"regexp"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// The cleanup finds a forgotten stack by these tags and nothing else. The pretend
// provider in the Terraform tests can't show them, so this reads the file.
func TestTheProviderTagsEverything(t *testing.T) {
	text, err := os.ReadFile("terraform/versions.tf")
	if err != nil {
		t.Fatal(err)
	}
	tags := regexp.MustCompile(`(?s)\n  default_tags \{\n    tags = \{\n(.*?)\n    \}\n`).FindSubmatch(text)
	if tags == nil {
		t.Fatal("the provider has no default_tags")
	}
	for name, value := range map[string]string{
		core.TagProject:     `"` + core.ProjectName + `"`,
		core.TagStack:       `var.stack`,
		core.TagDeleteAfter: `timeadd(plantimestamp(), "4h")`,
	} {
		line := regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(name) + `\s*=\s*` + regexp.QuoteMeta(value) + `$`)
		if !line.Match(tags[1]) {
			t.Errorf("%s isn't %s in:\n%s", name, value, tags[1])
		}
	}
}
