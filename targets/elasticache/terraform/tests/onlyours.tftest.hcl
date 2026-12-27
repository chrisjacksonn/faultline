# A power cut may only ever reach the clusters of this stack, and AWS may only
# work on them at the time that the README names.
mock_provider "aws" {
  mock_data "aws_availability_zones" {
    defaults = { names = ["us-east-2a", "us-east-2b", "us-east-2c"] }
  }

  mock_data "aws_region" {
    defaults = { region = "us-east-2" }
  }

  mock_data "aws_caller_identity" {
    defaults = { account_id = "123456789012" }
  }

  mock_data "aws_default_tags" {
    defaults = { tags = { project = "faultline", stack = "elasticache", delete-after = "2027-01-02T15:04:05Z" } }
  }

  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::123456789012:role/pretend" }
  }

  mock_resource "aws_elasticache_replication_group" {
    defaults = { arn = "arn:aws:elasticache:us-east-2:123456789012:replicationgroup:pretend" }
  }
}

variables {
  clusters = { a = "redis", b = "valkey" }
}

run "only_our_own_clusters" {
  command = apply

  assert {
    condition = { for s in jsondecode(aws_iam_role_policy.fis.policy).Statement : join(" ", flatten([s.Action])) => flatten([s.Resource]) } == {
      "elasticache:InterruptClusterAzPower"                    = [for g in aws_elasticache_replication_group.this : g.arn]
      "elasticache:DescribeReplicationGroups tag:GetResources" = ["*"]
    }
    error_message = "The role that cuts the power may only touch this stack's clusters, and has to be able to look at all of them to find the right one."
  }

  assert {
    condition = [for s in jsondecode(aws_iam_role.fis.assume_role_policy).Statement : [s.Principal, s.Condition]] == [
      [{ Service = "fis.amazonaws.com" }, { StringEquals = { "aws:SourceAccount" = "123456789012" } }],
    ]
    error_message = "Only FIS may use that role, and only for this account."
  }

  assert {
    condition = alltrue([for t in aws_fis_experiment_template.power_cut :
      one(one(t.target).resource_tag).key == "faultline-cluster" && one(t.target).resource_type == "aws:elasticache:replicationgroup"
    ])
    error_message = "A power cut picks its cluster by the tag that no other cluster has."
  }

  assert {
    condition = toset(flatten([for s in jsondecode(local.crash_policy).Statement : s.Resource if s.Action == "fis:StartExperiment"])) == toset(concat(
      [for t in aws_fis_experiment_template.power_cut : "arn:aws:fis:us-east-2:123456789012:experiment-template/${t.id}"],
      ["arn:aws:fis:us-east-2:123456789012:experiment/*"],
    ))
    error_message = "The runner may only start this stack's own power cuts."
  }

  assert {
    condition = alltrue([for g in aws_elasticache_replication_group.this :
      g.maintenance_window == "mon:18:00-mon:19:00" &&
      g.parameter_group_name == aws_elasticache_parameter_group.this[g.engine].name &&
      g.security_group_ids == toset([module.runner.db_security_group_id])
    ])
    error_message = "Every cluster has the maintenance hour from the README, the parameter group that never evicts, and lets in nobody but the runner."
  }
}

# Two stacks can be up at the same time, with clusters that have the same short
# name. FIS looks for the tag in the whole account and region.
run "the_tag_names_the_stack" {
  command = apply

  variables {
    stack = "second"
  }

  assert {
    condition     = { for name, g in aws_elasticache_replication_group.this : name => g.tags.faultline-cluster } == { a = "second-a", b = "second-b" }
    error_message = "Another stack's cluster with the same name may not have the same tag."
  }

  assert {
    condition     = toset([for t in aws_fis_experiment_template.power_cut : one(one(t.target).resource_tag).value]) == toset(["second-a", "second-b"])
    error_message = "A power cut looks for this stack's cluster, and not for any with that name."
  }
}
