package runner_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// tagging says which call moves the tags of a resource, by the start of its type
// in Terraform. The first one that fits counts, and an empty one has no tags.
var tagging = []struct{ prefix, action string }{
	{"aws_iam_role_policy", ""},
	{"aws_iam_role", "iam:TagRole"},
	{"aws_iam_instance_profile", "iam:TagInstanceProfile"},
	{"aws_route_table_association", ""},
	{"aws_route_table", "ec2:CreateTags"},
	{"aws_vpc", "ec2:CreateTags"},
	{"aws_subnet", "ec2:CreateTags"},
	{"aws_security_group", "ec2:CreateTags"},
	{"aws_internet_gateway", "ec2:CreateTags"},
	{"aws_instance", "ec2:CreateTags"},
	{"aws_ec2_tag", "ec2:CreateTags"},
	{"aws_s3_object", ""},
	{"aws_s3_bucket", "s3:PutBucketTagging"},
	{"aws_ssm_parameter", "ssm:AddTagsToResource"},
	{"aws_fis_", "fis:TagResource"},
	{"aws_rds_", "rds:AddTagsToResource"},
	{"aws_db_", "rds:AddTagsToResource"},
	{"aws_docdb_", "rds:AddTagsToResource"},
	{"aws_elasticache_", "elasticache:AddTagsToResource"},
	{"aws_memorydb_", "memorydb:TagResource"},
}

// What the server can't do without. Moving delete-after takes a call of its own
// for every kind of thing, and if one isn't allowed, the first crash ends the batch.
func TestTheServerMayDoItsJob(t *testing.T) {
	allowed := terraform(t, "permissions.tf")
	need := func(why string, actions ...string) {
		for _, action := range actions {
			if !strings.Contains(allowed, `"`+action+`"`) {
				t.Errorf("the server may not call %s, for %s", action, why)
			}
		}
	}
	need("Session Manager", "ssm:UpdateInstanceInformation", "ssmmessages:CreateControlChannel",
		"ssmmessages:CreateDataChannel", "ssmmessages:OpenControlChannel", "ssmmessages:OpenDataChannel")
	need("its scripts", "s3:GetObject", "s3:ListBucket", "s3:PutObject")
	need("reaching the database", "ssm:GetParameter")
	need("finding the stack and moving its tags", "tag:GetResources", "tag:TagResources", "s3:GetBucketTagging",
		"iam:ListRoles", "iam:ListRoleTags", "iam:ListInstanceProfiles", "iam:ListInstanceProfileTags")

	all := terraform(t, "*.tf") + terraform(t, "../../targets/*/terraform/*.tf")
	for _, m := range regexp.MustCompile(`(?m)^resource "(\w+)"`).FindAllStringSubmatch(all, -1) {
		known := false
		for _, c := range tagging {
			if strings.HasPrefix(m[1], c.prefix) {
				known = true
				if c.action != "" {
					need(m[1], c.action)
				}
				break
			}
		}
		if !known {
			t.Errorf("which call moves the tags of %s? Add it to the list here", m[1])
		}
	}
}

// The policies that tests/permissions.tftest.hcl looks at have to be all there are.
func TestTheServerHasNoOtherPolicy(t *testing.T) {
	all := terraform(t, "*.tf")
	if n := strings.Count(all, `resource "aws_iam_role_policy" `); n != 3 {
		t.Errorf("there are %d policies, want the runner's, the lease's and the crash's", n)
	}
	if extra := regexp.MustCompile(`aws_iam_\w*attachment|managed_policy_arns|inline_policy`).FindString(all); extra != "" {
		t.Errorf("%s gives the server rights that no test looks at", extra)
	}
}

func terraform(t *testing.T, pattern string) string {
	t.Helper()
	files, err := filepath.Glob(pattern)
	if err != nil || len(files) == 0 {
		t.Fatalf("no Terraform in %s: %v", pattern, err)
	}
	var all strings.Builder
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		all.Write(b)
	}
	return all.String()
}
