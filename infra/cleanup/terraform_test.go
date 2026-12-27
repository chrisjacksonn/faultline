package cleanup

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/chrisjacksonn/faultline/internal/core"
)

// terraformKinds says what each Terraform resource type becomes on AWS. An
// empty list means that it isn't a thing of its own and goes with another one.
//
// A new type in any database's Terraform fails the test below until it's here,
// and then the other test below until it can be deleted.
var terraformKinds = map[string][]string{
	"aws_vpc":                             {"ec2:vpc"},
	"aws_subnet":                          {"ec2:subnet"},
	"aws_security_group":                  {"ec2:security-group"},
	"aws_vpc_security_group_egress_rule":  {"ec2:security-group-rule"},
	"aws_vpc_security_group_ingress_rule": {"ec2:security-group-rule"},
	"aws_internet_gateway":                {"ec2:internet-gateway"},
	"aws_route_table":                     {"ec2:route-table"},
	"aws_route_table_association":         {},
	"aws_vpc_endpoint":                    {"ec2:vpc-endpoint"},
	"aws_instance":                        {"ec2:instance", "ec2:volume", "ec2:network-interface"},
	"aws_ec2_tag":                         {},
	"aws_network_interface":               {"ec2:network-interface"},
	"aws_ebs_volume":                      {"ec2:volume"},
	"aws_volume_attachment":               {},

	"aws_iam_role":                   {"iam:role"},
	"aws_iam_role_policy":            {},
	"aws_iam_role_policy_attachment": {},
	"aws_iam_instance_profile":       {"iam:instance-profile"},

	"aws_s3_bucket":               {"s3:bucket"},
	"aws_s3_object":               {},
	"aws_s3_bucket_policy":        {},
	"aws_s3_bucket_versioning":    {},
	"aws_ssm_parameter":           {"ssm:parameter"},
	"aws_cloudwatch_log_group":    {"logs:log-group"},
	"aws_fis_experiment_template": {"fis:experiment-template"},

	"aws_rds_cluster":                   {"rds:cluster", "rds:cluster-snapshot"},
	"aws_rds_cluster_instance":          {"rds:db"},
	"aws_db_instance":                   {"rds:db", "rds:snapshot"},
	"aws_db_subnet_group":               {"rds:subgrp"},
	"aws_db_parameter_group":            {"rds:pg"},
	"aws_rds_cluster_parameter_group":   {"rds:cluster-pg"},
	"aws_docdb_cluster":                 {"rds:cluster", "rds:cluster-snapshot"},
	"aws_docdb_cluster_instance":        {"rds:db"},
	"aws_docdb_subnet_group":            {"rds:subgrp"},
	"aws_docdb_cluster_parameter_group": {"rds:cluster-pg"},

	"aws_elasticache_replication_group": {"elasticache:replicationgroup", "elasticache:cluster", "elasticache:snapshot"},
	"aws_elasticache_subnet_group":      {"elasticache:subnetgroup"},
	"aws_elasticache_parameter_group":   {"elasticache:parametergroup"},
	"aws_elasticache_user":              {"elasticache:user"},
	"aws_elasticache_user_group":        {"elasticache:usergroup"},

	"aws_memorydb_cluster":         {"memorydb:cluster", "memorydb:snapshot"},
	"aws_memorydb_subnet_group":    {"memorydb:subnetgroup"},
	"aws_memorydb_parameter_group": {"memorydb:parametergroup"},
	"aws_memorydb_user":            {"memorydb:user"},
	"aws_memorydb_acl":             {"memorydb:acl"},
}

func TestEverythingOurTerraformMakesCanBeDeleted(t *testing.T) {
	files, err := filepath.Glob("../../targets/*/terraform/*.tf")
	if err != nil {
		t.Fatal(err)
	}
	runner, err := filepath.Glob("../runner/*.tf")
	if err != nil || len(runner) == 0 || len(files) < 5 {
		t.Fatalf("didn't find the Terraform: %d and %d files, %v", len(files), len(runner), err)
	}
	resource := regexp.MustCompile(`(?m)^\s*resource\s+"([a-z0-9_]+)"`)
	// A module's source has a slash in it. Other things called source don't.
	source := regexp.MustCompile(`(?m)^\s*source\s*=\s*"([^"]*/[^"]*)"`)
	providers := regexp.MustCompile(`^hashicorp/[a-z]+$`)
	for _, file := range append(files, runner...) {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range resource.FindAllStringSubmatch(string(text), -1) {
			if _, ok := terraformKinds[m[1]]; !ok {
				t.Errorf("%s makes a %s, which cleanup doesn't know", file, m[1])
			}
		}
		// Someone else's module could make anything, out of sight of this test.
		for _, m := range source.FindAllStringSubmatch(string(text), -1) {
			if s := m[1]; s != "../../../infra/runner" && !providers.MatchString(s) {
				t.Errorf("%s uses %s", file, s)
			}
		}
	}
	for terraform, list := range terraformKinds {
		for _, k := range list {
			if _, ok := kinds[k]; !ok {
				t.Errorf("%s makes a %s, which can't be deleted", terraform, k)
			}
		}
	}
}

// The cleanup finds a forgotten stack by these tags, and without them it would cost
// money for as long as nobody looks. Terraform's own tests can't see them, because they
// replace the provider that adds them.
func TestTerraformTagsEveryStack(t *testing.T) {
	files, err := filepath.Glob("../../targets/*/terraform/versions.tf")
	if err != nil || len(files) != 5 {
		t.Fatalf("found %q, %v", files, err)
	}
	defaults := regexp.MustCompile(`(?s)provider "aws" \{\s*default_tags \{\s*tags = \{(.*?)\n\s*\}`)
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		tags := defaults.FindSubmatch(text)
		if tags == nil {
			t.Errorf("%s has no default tags", file)
			continue
		}
		for name, want := range map[string]string{
			core.TagProject:     `"` + core.ProjectName + `"`,
			core.TagStack:       "var.stack",
			core.TagDeleteAfter: fmt.Sprintf(`timeadd(plantimestamp(), "%.0fh")`, core.CleanupAfter.Hours()),
		} {
			line := regexp.MustCompile(`(?m)^\s*` + name + `\s*=\s*` + regexp.QuoteMeta(want) + `$`)
			if !line.Match(tags[1]) {
				t.Errorf("%s has no tag %s = %s", file, name, want)
			}
		}
	}
}

func TestAWholeStackOfEveryTypeGoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fake{}
		past := from(-15 * time.Minute)
		databases(f, past)
		network(f, "all", past)
		extras(f, "all", past)

		var made []string
		for _, thing := range f.things {
			made = append(made, parseARN(thing.arn).kind)
		}
		for terraform, list := range terraformKinds {
			for _, k := range list {
				if !slices.Contains(made, k) {
					t.Errorf("the pretend stack has no %s, for %s", k, terraform)
				}
			}
		}
		// The databases sit in the network, so it has to wait for them.
		var network []*fakeThing
		for _, id := range []string{"subnet-all", "sg-db-all"} {
			network = append(network, f.things[slices.IndexFunc(f.things, func(x *fakeThing) bool { return x.name() == id })])
		}
		for _, kind := range []string{"rds:db", "elasticache:replicationgroup", "memorydb:cluster"} {
			for _, thing := range f.things {
				if parseARN(thing.arn).kind == kind {
					thing.uses = append(thing.uses, network...)
				}
			}
		}

		passes := run(t, f)
		if passes > 6 || len(f.things) != 0 {
			t.Errorf("took %d passes and left %d things", passes, len(f.things))
		}
	})
}
