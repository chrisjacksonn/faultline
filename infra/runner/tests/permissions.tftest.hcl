mock_provider "aws" {
  mock_data "aws_availability_zones" {
    defaults = { names = ["us-east-2a", "us-east-2b", "us-east-2c"] }
  }

  mock_data "aws_region" {
    defaults = { region = "us-east-2" }
  }

  mock_resource "aws_s3_bucket" {
    defaults = { arn = "arn:aws:s3:::faultline-test-logs" }
  }
}

variables {
  stack        = "test"
  db_port      = 5432
  databases    = {}
  crash_policy = "{\"Version\":\"2012-10-17\",\"Statement\":[{\"Effect\":\"Allow\",\"Action\":\"rds:FailoverDBCluster\",\"Resource\":\"*\"}]}"
}

run "the_server_may_do_its_job_and_nothing_else" {
  assert {
    condition     = one([for s in jsondecode(aws_iam_role_policy.runner.policy).Statement : s.Resource if s.Sid == "ReadHowToReachItsDatabases"]) == "arn:aws:ssm:us-east-2:*:parameter/faultline/test/*"
    error_message = "The server may only read its own stack's parameters."
  }

  assert {
    condition     = alltrue([for s in jsondecode(aws_iam_role_policy.runner.policy).Statement : startswith(s.Resource, "arn:aws:s3:::faultline-test-logs") if strcontains(jsonencode(s.Action), "s3:")])
    error_message = "The server may only use its own bucket."
  }

  # A new server has to read the earlier runs, to number its own after them.
  assert {
    condition     = one([for s in jsondecode(aws_iam_role_policy.runner.policy).Statement : toset(flatten([s.Action])) if s.Resource == "arn:aws:s3:::faultline-test-logs/runs/*"]) == toset(["s3:GetObject", "s3:PutObject"])
    error_message = "The server has to copy its runs to the bucket and back."
  }

  assert {
    condition     = one([for s in jsondecode(aws_iam_role_policy.lease.policy).Statement : s.Condition if s.Sid == "MoveItsDeadline"]) == { StringEquals = { "aws:ResourceTag/stack" = "test" }, "ForAllValues:StringEquals" = { "aws:TagKeys" = "delete-after" } }
    error_message = "The server may only move delete-after, and only in its own stack."
  }

  assert {
    condition     = aws_iam_role_policy.crash.policy == var.crash_policy
    error_message = "The database's crash calls have to be allowed."
  }
}
