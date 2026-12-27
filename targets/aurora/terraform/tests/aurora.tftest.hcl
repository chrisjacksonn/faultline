# These tests pretend to be AWS, so they need no account and cost nothing.
mock_provider "aws" {
  mock_data "aws_availability_zones" {
    defaults = { names = ["us-east-2a", "us-east-2b", "us-east-2c"] }
  }

  mock_data "aws_default_tags" {
    defaults = { tags = { project = "faultline", stack = "aurora", delete-after = "2027-01-02T15:04:05Z" } }
  }
}

run "writer_and_reader_in_two_zones" {
  command = plan

  assert {
    condition     = length(aws_rds_cluster_instance.this) == 2 && alltrue([for i in aws_rds_cluster_instance.this : i.instance_class == "db.t4g.medium"])
    error_message = "A writer and a reader, both db.t4g.medium."
  }

  assert {
    condition     = aws_rds_cluster_instance.this[0].availability_zone != aws_rds_cluster_instance.this[1].availability_zone
    error_message = "The two instances have to be in different zones."
  }

  assert {
    condition     = alltrue([for i in aws_rds_cluster_instance.this : !i.publicly_accessible && !i.auto_minor_version_upgrade])
    error_message = "No public databases and no upgrades in the middle of a test."
  }
}

run "standard_storage_and_nothing_left_behind" {
  command = apply # AWS fills in the storage type, so it isn't known before

  assert {
    condition     = aws_rds_cluster.this.engine_version == "17.11" && aws_rds_cluster.this.engine_lifecycle_support == "open-source-rds-extended-support-disabled"
    error_message = "Engine 17.11 with extended support off."
  }

  assert {
    condition     = aws_rds_cluster.this.storage_type != "aurora-iopt1" && aws_rds_cluster.this.backup_retention_period == 1
    error_message = "Standard storage and one day of backups."
  }

  assert {
    condition     = aws_rds_cluster.this.skip_final_snapshot && !aws_rds_cluster.this.deletion_protection && aws_rds_cluster.this.delete_automated_backups
    error_message = "terraform destroy has to work first time and leave no backups."
  }
}

run "the_runner_may_only_fail_over_and_look" {
  # The names that the policy points at only exist after an apply, which costs
  # nothing when AWS is pretend.
  command = apply

  assert {
    condition = toset(flatten([for s in jsondecode(local.crash_policy).Statement : s.Action])) == toset([
      "rds:FailoverDBCluster", "rds:DescribeDBClusters", "rds:DescribeDBInstances", "rds:DescribeEvents",
    ])
    error_message = "The runner gets the calls the code makes and no others."
  }

  assert {
    condition     = [for s in jsondecode(local.crash_policy).Statement : s.Action if s.Resource == "*"] == ["rds:DescribeEvents"]
    error_message = "Only DescribeEvents may be allowed on everything."
  }
}
