# These tests pretend to be AWS, so they need no account and cost nothing.
mock_provider "aws" {
  mock_data "aws_availability_zones" {
    defaults = { names = ["us-east-2a", "us-east-2b", "us-east-2c"] }
  }

  mock_data "aws_default_tags" {
    defaults = { tags = { project = "faultline", stack = "mysql", delete-after = "2027-01-02T15:04:05Z" } }
  }
}

run "one_small_instance_with_a_standby" {
  command = plan

  assert {
    condition     = aws_db_instance.this.instance_class == "db.t4g.micro" && aws_db_instance.this.multi_az
    error_message = "One db.t4g.micro with a standby."
  }

  assert {
    condition     = aws_db_instance.this.engine_version == "8.4.13" && aws_db_instance.this.engine_lifecycle_support == "open-source-rds-extended-support-disabled"
    error_message = "MySQL 8.4.13 with extended support off."
  }

  assert {
    condition     = aws_db_instance.this.storage_type == "gp3" && aws_db_instance.this.allocated_storage == 20
    error_message = "20 GB of gp3."
  }

  assert {
    condition     = !aws_db_instance.this.publicly_accessible && !aws_db_instance.this.auto_minor_version_upgrade
    error_message = "No public database and no upgrades in the middle of a test."
  }
}

run "commits_cost_what_they_usually_do" {
  command = plan

  assert {
    condition     = aws_db_instance.this.backup_retention_period == 1
    error_message = "One day of backups, which keeps the binary log on."
  }

  assert {
    condition     = { for p in aws_db_parameter_group.this.parameter : p.name => p.value } == { max_connect_errors = "1000000", require_secure_transport = "1" }
    error_message = "Only the lockout limit and TLS may differ from AWS's defaults."
  }
}

run "nothing_left_behind" {
  command = plan

  assert {
    condition     = aws_db_instance.this.skip_final_snapshot && !aws_db_instance.this.deletion_protection && aws_db_instance.this.delete_automated_backups
    error_message = "terraform destroy has to work first time and leave no backups."
  }

  assert {
    condition     = aws_db_instance.this.backup_window == "17:00-17:30" && aws_db_instance.this.maintenance_window == "mon:18:00-mon:18:30"
    error_message = "The windows that the README names."
  }
}

run "the_runner_may_only_reboot_and_look" {
  # The names that the policy points at only exist after an apply, which costs
  # nothing when AWS is pretend.
  command = apply

  assert {
    condition = toset(flatten([for s in jsondecode(local.crash_policy).Statement : s.Action])) == toset([
      "rds:RebootDBInstance", "rds:DescribeDBInstances", "rds:DescribeEvents",
    ])
    error_message = "The runner gets the calls the code makes and no others."
  }

  assert {
    condition     = [for s in jsondecode(local.crash_policy).Statement : s.Action if s.Resource == "*"] == ["rds:DescribeEvents"]
    error_message = "Only DescribeEvents may be allowed on everything."
  }
}

run "a_second_apply_keeps_the_password" {
  # uuid() makes up another password on every plan. The run above was an apply, and
  # this is the plan after it. A password that's about to change isn't known yet in
  # a plan, so this fails then too.
  command = plan

  assert {
    condition     = nonsensitive(aws_db_instance.this.password) != ""
    error_message = "The password has to stay the one that the first apply made up."
  }
}
