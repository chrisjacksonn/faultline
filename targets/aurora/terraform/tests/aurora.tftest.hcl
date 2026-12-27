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

  assert {
    condition = toset(flatten([for s in jsondecode(local.crash_policy).Statement : s.Resource if s.Resource != "*"])) == toset(
      concat([aws_rds_cluster.this.arn], aws_rds_cluster_instance.this[*].arn)
    )
    error_message = "The runner may fail over this stack's cluster and nobody else's."
  }
}

run "nothing_else_happens_during_a_test" {
  command = plan

  assert {
    condition     = aws_rds_cluster.this.preferred_backup_window == "17:00-17:30"
    error_message = "Backups run when the README says."
  }

  assert {
    condition = alltrue([
      for w in concat([aws_rds_cluster.this.preferred_maintenance_window], aws_rds_cluster_instance.this[*].preferred_maintenance_window) : w == "mon:18:00-mon:18:30"
    ])
    error_message = "Maintenance on the cluster and on both instances happens when the README says."
  }
}

run "in_the_private_network_of_the_runner" {
  command = apply # the names of the subnets only exist after it

  assert {
    condition     = toset(aws_db_subnet_group.this.subnet_ids) == toset(module.runner.db_subnet_ids)
    error_message = "The databases go in the subnets that have no route to the internet."
  }

  assert {
    condition     = alltrue([for g in concat([aws_rds_cluster.this.db_subnet_group_name], aws_rds_cluster_instance.this[*].db_subnet_group_name) : g == aws_db_subnet_group.this.name])
    error_message = "Without a subnet group of its own, the cluster lands in the account's default network."
  }

  assert {
    condition     = aws_rds_cluster.this.vpc_security_group_ids == toset([module.runner.db_security_group_id])
    error_message = "Only the runner may reach the database."
  }
}

# Moving the deadline takes another apply. The password mustn't change with it, because
# a batch that's running only knows the old one.
run "another_apply_keeps_the_password" {
  command = plan # on top of the cluster that the applies above made

  # A new password would be unknown until the apply, and then this can't be answered.
  assert {
    condition     = aws_rds_cluster.this.master_password != ""
    error_message = "The cluster keeps the password from the first apply."
  }
}
