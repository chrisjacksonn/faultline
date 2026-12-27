# These tests pretend to be AWS, so they need no account and cost nothing.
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
  clusters = {
    a = "redis"
    b = "valkey"
    c = "valkey-async"
    d = "valkey-sync"
    e = "valkey-large"
  }
}

run "the_five_setups" {
  command = apply # the IDs that the templates and policies name only exist then

  assert {
    condition = { for name, g in aws_elasticache_replication_group.this : name => "${g.engine} ${g.engine_version} ${g.node_type}" } == {
      a = "redis 7.1 cache.t4g.micro"
      b = "valkey 9.0 cache.t4g.micro"
      c = "valkey 9.0 cache.m6g.large"
      d = "valkey 9.0 cache.m6g.large"
      e = "valkey 9.0 cache.m6g.large"
    }
    error_message = "Each setup has its engine, version and node size."
  }

  assert {
    condition     = aws_elasticache_replication_group.this["c"].durability == "async" && aws_elasticache_replication_group.this["d"].durability == "sync" && aws_elasticache_replication_group.this["e"].durability == "disabled"
    error_message = "Each durable setup asks for its own durability."
  }

  assert {
    condition = alltrue([for g in aws_elasticache_replication_group.this :
      g.cluster_mode == "enabled" && g.num_node_groups == 1 && g.replicas_per_node_group == 1 && g.multi_az_enabled && g.automatic_failover_enabled
    ])
    error_message = "One shard with a replica in another zone, which takes over by itself."
  }

  assert {
    condition     = alltrue([for g in aws_elasticache_replication_group.this : g.transit_encryption_enabled && g.snapshot_retention_limit == 0 && !tobool(g.auto_minor_version_upgrade) && g.final_snapshot_identifier == null])
    error_message = "TLS on, no snapshots and no upgrades."
  }

  assert {
    condition = alltrue([for p in aws_elasticache_parameter_group.this :
      { for x in p.parameter : x.name => x.value } == { cluster-enabled = "yes", maxmemory-policy = "noeviction" }
    ]) && toset([for p in aws_elasticache_parameter_group.this : p.family]) == toset(["redis7", "valkey9"])
    error_message = "Our own parameter groups, which never evict a key."
  }

  assert {
    condition = length(aws_fis_experiment_template.power_cut) == 15 && alltrue([for key, t in aws_fis_experiment_template.power_cut :
      one(one(t.target).resource_tag).value == aws_elasticache_replication_group.this[split("/", key)[0]].tags.faultline-cluster &&
      one(t.target).parameters.availabilityZoneIdentifier == split("/", key)[1] &&
      one(one(t.action).parameter).value == "PT3M"
    ])
    error_message = "A three minute cut for every cluster and zone, aimed at that cluster's own tag."
  }

  assert {
    condition     = length(toset([for g in aws_elasticache_replication_group.this : g.tags.faultline-cluster])) == 5
    error_message = "No two clusters may share the tag that a power cut picks them by."
  }

  assert {
    condition = toset(flatten([for s in jsondecode(local.crash_policy).Statement : s.Action])) == toset([
      "elasticache:TestFailover", "elasticache:DescribeReplicationGroups", "elasticache:DescribeCacheClusters",
      "elasticache:DescribeEvents", "fis:StartExperiment", "fis:GetExperiment", "fis:ListExperiments",
      "cloudtrail:LookupEvents", "iam:CreateServiceLinkedRole",
    ])
    error_message = "The runner gets the calls the code makes and no others."
  }

  assert {
    condition = flatten([for s in jsondecode(local.crash_policy).Statement : s.Action if s.Resource == "*"]) == [
      "elasticache:DescribeEvents", "fis:ListExperiments", "cloudtrail:LookupEvents",
    ]
    error_message = "Only the calls that AWS can't narrow may be allowed on everything."
  }

  assert {
    condition = length(local.databases) == 5 && alltrue([for name, d in local.databases :
      d.setup == var.clusters[name] &&
      d.ids.group == aws_elasticache_replication_group.this[name].replication_group_id &&
      d.endpoint == "${aws_elasticache_replication_group.this[name].configuration_endpoint_address}:6379" &&
      alltrue([for zone in module.runner.zones : d.ids["template-${zone}"] == aws_fis_experiment_template.power_cut["${name}/${zone}"].id])
    ])
    error_message = "Every batch gets its own cluster and that cluster's own power cuts."
  }
}

run "a_setup_that_does_not_exist" {
  command = plan

  variables {
    clusters = { a = "valkey-durable" }
  }

  expect_failures = [var.clusters]
}

run "a_name_that_is_too_long" {
  command = plan

  variables {
    clusters = { a-name-that-goes-on-far-too-long = "valkey" }
  }

  expect_failures = [var.clusters]
}
