package runner_test

import (
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// Terraform writes what the database folders give it to SSM as a core.Config. It
// drops a field that variables.tf doesn't list, without a word, and faultline
// refuses one that core.Config doesn't have. Either way no batch can run.
func TestTheDatabasesFitTheConfig(t *testing.T) {
	_, object, _ := strings.Cut(terraform(t, "variables.tf"), `variable "databases"`)
	object, _, _ = strings.Cut(object, "}))")
	made := map[string]bool{"stack": true, "region": true} // these two come from parameters.tf
	for _, field := range regexp.MustCompile(`(?m)^    (\w+)\s*=`).FindAllStringSubmatch(object, -1) {
		made[field[1]] = true
	}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[core.Config]()) {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name != "-" && !made[name] {
			t.Errorf("faultline reads %s from the parameter, and Terraform never writes it", name)
		}
		delete(made, name)
	}
	for name := range made {
		t.Errorf("faultline refuses the parameter, because it doesn't know %s", name)
	}
}
