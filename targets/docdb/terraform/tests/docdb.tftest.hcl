# These tests pretend to be AWS, so they need no account and cost nothing.
mock_provider "aws" {
  mock_data "aws_availability_zones" {
    defaults = { names = ["us-east-2a", "us-east-2b", "us-east-2c"] }
  }

  mock_data "aws_default_tags" {
    defaults = { tags = { project = "faultline", stack = "docdb", delete-after = "2027-01-02T15:04:05Z" } }
  }
}

run "primary_and_replica_in_two_zones" {
  command = plan

  assert {
    condition     = length(aws_docdb_cluster_instance.this) == 2 && alltrue([for i in aws_docdb_cluster_instance.this : i.instance_class == "db.t4g.medium"])
    error_message = "A primary and a replica, both db.t4g.medium."
  }

  assert {
    condition     = aws_docdb_cluster_instance.this[0].availability_zone != aws_docdb_cluster_instance.this[1].availability_zone
    error_message = "The two instances have to be in different zones."
  }

  assert {
    condition     = alltrue([for i in aws_docdb_cluster_instance.this : i.auto_minor_version_upgrade == false])
    error_message = "No upgrades in the middle of a test."
  }
}

run "what_the_results_are_about" {
  command = apply # some of these are only known afterwards, and pretend is free

  assert {
    condition     = aws_docdb_cluster.this.engine_version == "8.0.3" && aws_docdb_cluster.this.storage_type == "standard"
    error_message = "Engine 8.0.3 on Standard storage."
  }

  assert {
    condition     = length(aws_docdb_subnet_group.this.subnet_ids) == 3 && toset(aws_docdb_cluster.this.vpc_security_group_ids) == toset([module.runner.db_security_group_id])
    error_message = "Three subnets, and only the runner may connect."
  }

  assert {
    condition     = aws_docdb_cluster.this.skip_final_snapshot && !aws_docdb_cluster.this.deletion_protection && aws_docdb_cluster.this.backup_retention_period == 1
    error_message = "terraform destroy has to work first time."
  }

  assert {
    condition = (
      aws_docdb_cluster.this.preferred_backup_window == "19:00-19:30" &&
      aws_docdb_cluster.this.preferred_maintenance_window == "mon:20:00-mon:20:30" &&
      alltrue([for i in aws_docdb_cluster_instance.this : i.preferred_maintenance_window == "mon:20:00-mon:20:30"])
    )
    error_message = "The windows have to be the ones in the README, or AWS may restart something during a run."
  }
}

run "the_runner_may_only_fail_over_and_look" {
  # The names that the policy points at only exist after an apply.
  command = apply

  assert {
    condition = toset(flatten([for s in jsondecode(local.crash_policy).Statement : s.Action])) == toset([
      "rds:FailoverDBCluster", "rds:DescribeDBClusters", "rds:DescribeDBInstances", "rds:DescribeEvents",
    ])
    error_message = "The runner gets the calls the code makes and no others."
  }

  assert {
    condition     = [for s in jsondecode(local.crash_policy).Statement : s.Action if s.Resource != "*"] == [["rds:FailoverDBCluster", "rds:DescribeDBClusters"]]
    error_message = "The failover is only allowed on this cluster and its instances."
  }

  assert {
    condition = toset(jsondecode(local.crash_policy).Statement[0].Resource) == toset(
      concat([aws_docdb_cluster.this.arn], aws_docdb_cluster_instance.this[*].arn)
    )
    error_message = "The failover names an instance, so without those AWS turns it down."
  }
}

# Moving the deadline takes another apply. The password mustn't change with it, because
# a batch that's running only knows the old one.
run "another_apply_keeps_the_password" {
  command = plan # on top of the cluster that the applies above made

  # A new password would be unknown until the apply, and then this can't be answered.
  assert {
    condition     = aws_docdb_cluster.this.master_password != ""
    error_message = "The cluster keeps the password from the first apply."
  }
}
