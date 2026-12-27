package cleanup

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

// The Lambda's policy has to allow every call the code makes, or a stack would
// be left behind on the real thing while every other test passes.
func TestTheLambdaMayMakeEveryCall(t *testing.T) {
	policy, err := os.ReadFile("terraform/iam.tf")
	if err != nil {
		t.Fatal(err)
	}
	// Where IAM's name for a call isn't the call's own.
	other := map[string][]string{
		"s3:ListObjectVersions": {"s3:ListBucketVersions"},
		"s3:DeleteObjects":      {"s3:DeleteObject", "s3:DeleteObjectVersion"},
	}
	services := map[string]string{"tagging": "tag"}
	all := reflect.TypeFor[clients]()
	for i := range all.NumField() {
		field := all.Field(i)
		service := field.Name
		if s := services[service]; s != "" {
			service = s
		}
		for j := range field.Type.NumMethod() {
			call := field.Type.Method(j).Name
			if strings.HasPrefix(call, "Tag") { // only the lease tags, and it runs on the server
				continue
			}
			actions := other[service+":"+call]
			if actions == nil {
				actions = []string{service + ":" + call}
			}
			for _, a := range actions {
				if !strings.Contains(string(policy), `"`+a+`"`) {
					t.Errorf("the policy doesn't allow %s", a)
				}
			}
		}
	}
}
