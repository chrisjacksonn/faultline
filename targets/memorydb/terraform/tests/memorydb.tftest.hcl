# These tests pretend to be AWS, so they need no account and cost nothing.
mock_provider "aws" {
  mock_data "aws_availability_zones" {
    defaults = { names = ["us-east-1a", "us-east-1b", "us-east-1c"] }
  }

  mock_resource "aws_memorydb_cluster" {
    defaults = {
      arn              = "arn:aws:memorydb:us-east-1:123456789012:cluster/memorydb"
      cluster_endpoint = [{ address = "cluster.example", port = 6379 }]
    }
  }
}

run "the_smallest_shard_with_one_replica" {
  assert {
    condition = (
      aws_memorydb_cluster.this.engine == "valkey" &&
      aws_memorydb_cluster.this.engine_version == "7.3" &&
      aws_memorydb_cluster.this.node_type == "db.t4g.small" &&
      aws_memorydb_cluster.this.num_shards == 1 &&
      aws_memorydb_cluster.this.num_replicas_per_shard == 1
    )
    error_message = "The stack is one shard of Valkey 7.3 on two db.t4g.small."
  }

  assert {
    condition     = one(aws_memorydb_parameter_group.this.parameter).name == "maxmemory-policy" && one(aws_memorydb_parameter_group.this.parameter).value == "noeviction"
    error_message = "A full database must not evict keys."
  }

  assert {
    condition     = aws_memorydb_cluster.this.parameter_group_name == aws_memorydb_parameter_group.this.name
    error_message = "The cluster has to use our own parameter group."
  }

  assert {
    condition     = aws_memorydb_cluster.this.tls_enabled
    error_message = "TLS has to be on."
  }

  assert {
    condition     = aws_memorydb_cluster.this.snapshot_retention_limit == 0 && aws_memorydb_cluster.this.final_snapshot_name == null
    error_message = "No snapshots, so that destroy leaves nothing behind."
  }

  assert {
    condition     = !aws_memorydb_cluster.this.auto_minor_version_upgrade
    error_message = "The version must not change between runs."
  }

  assert {
    condition = (
      aws_memorydb_cluster.this.maintenance_window == "sun:08:00-sun:09:00" &&
      aws_memorydb_cluster.this.snapshot_window == "06:00-07:00"
    )
    error_message = "The windows have to be the ones in the README, away from the runs."
  }

  assert {
    condition     = aws_memorydb_cluster.this.acl_name == "open-access"
    error_message = "No password: only the runner can reach the port."
  }

  assert {
    condition     = aws_memorydb_cluster.this.security_group_ids == toset([module.runner.db_security_group_id]) && length(aws_memorydb_subnet_group.this.subnet_ids) == 3
    error_message = "The cluster belongs in the private subnets, behind the runner's rule."
  }
}

run "the_runner_can_reach_and_crash_it" {
  assert {
    condition = (
      local.database.endpoint == "cluster.example:6379" &&
      local.database.ids.cluster == aws_memorydb_cluster.this.name &&
      local.database.tls
    )
    error_message = "The runner needs the cluster endpoint, its name and TLS."
  }

  assert {
    condition = flatten([for s in jsondecode(local.crash_policy).Statement : s.Action]) == [
      "memorydb:DescribeClusters", "memorydb:FailoverShard", "memorydb:DescribeEvents", "cloudtrail:LookupEvents",
    ]
    error_message = "The runner gets these calls and no others."
  }

  assert {
    condition     = jsondecode(local.crash_policy).Statement[0].Resource == aws_memorydb_cluster.this.arn
    error_message = "Failing over is only allowed on this cluster."
  }
}
