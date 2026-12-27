mock_provider "aws" {
  mock_resource "aws_iam_role" {
    defaults = { arn = "arn:aws:iam::123456789012:role/faultline-cleanup" }
  }
  mock_resource "aws_lambda_function" {
    defaults = { arn = "arn:aws:lambda:us-east-1:123456789012:function:faultline-cleanup" }
  }
  mock_resource "aws_cloudwatch_event_rule" {
    defaults = { arn = "arn:aws:events:us-east-1:123456789012:rule/faultline-cleanup" }
  }
  mock_resource "aws_cloudwatch_log_group" {
    defaults = { arn = "arn:aws:logs:us-east-1:123456789012:log-group:/aws/lambda/faultline-cleanup" }
  }
}

mock_provider "archive" {}

run "runs_every_15_minutes_and_keeps_a_week_of_logs" {
  assert {
    condition     = aws_cloudwatch_event_rule.schedule.schedule_expression == "rate(15 minutes)"
    error_message = "It has to run every 15 minutes."
  }
  assert {
    condition     = aws_cloudwatch_log_group.lambda.retention_in_days == 7
    error_message = "No log is kept longer than a week."
  }
  assert {
    condition     = aws_lambda_function_event_invoke_config.cleanup.maximum_retry_attempts == 0
    error_message = "The next run is the retry."
  }
}

run "never_deletes_itself" {
  assert {
    condition     = local.tags.stack == "cleanup" && !contains(keys(local.tags), "delete-after")
    error_message = "The cleanup stack must have no deadline."
  }
  assert {
    condition = anytrue([
      for s in local.policy.Statement :
      s.Effect == "Deny" && try(s.Condition.StringEquals["aws:ResourceTag/stack"], "") == "cleanup" &&
      length(setsubtract(local.delete_actions, s.Action)) == 0
    ])
    error_message = "Every delete has to be denied on the cleanup stack."
  }
}

# The only deletes without a condition on the tags are S3's, limited by name,
# and the snapshot half of deleting a cluster.
run "only_deletes_our_things_that_have_a_deadline" {
  assert {
    condition = alltrue([
      for s in local.policy.Statement :
      (try(s.Condition.StringEquals["aws:ResourceTag/project"], "") == "faultline" &&
      try(s.Condition.Null["aws:ResourceTag/delete-after"], "") == "false") ||
      alltrue([for r in flatten([s.Resource]) : startswith(r, "arn:aws:s3:::faultline-")]) ||
      (join(",", s.Action) == "rds:DeleteDBCluster" && join(",", flatten([s.Resource])) == "arn:aws:rds:*:*:cluster-snapshot:*")
      if s.Effect == "Allow" && anytrue([for a in s.Action : can(regex(":(Delete|Detach|Remove|Revoke|Terminate)", a))])
    ])
    error_message = "A delete is allowed on things that aren't ours or have no deadline."
  }
  assert {
    condition     = alltrue([for a in local.delete_actions : !strcontains(a, "*")])
    error_message = "No wildcards in what may be deleted."
  }
}

# AWS's list of RDS permissions marks two things as required for
# rds:DeleteDBCluster, the cluster and a cluster snapshot. We never make that
# snapshot, so it has no tags, and a statement that asks for tags doesn't cover
# it. Allowed alone it deletes nothing, because the cluster is still needed too.
# https://docs.aws.amazon.com/service-authorization/latest/reference/list_amazonrds.html
run "may_delete_a_cluster_without_a_final_snapshot" {
  assert {
    condition = anytrue([
      for s in local.policy.Statement :
      s.Effect == "Allow" && contains(flatten([s.Action]), "rds:DeleteDBCluster") &&
      try(s.Condition, null) == null &&
      anytrue([for r in flatten([s.Resource]) : r == "*" || strcontains(r, ":cluster-snapshot:")])
    ])
    error_message = "rds:DeleteDBCluster isn't allowed on the snapshot that AWS lists as required, so a forgotten Aurora or DocumentDB cluster may stay."
  }
}

# A Lambda that never starts makes no noise. Forgotten databases just stay.
run "the_schedule_starts_the_lambda" {
  assert {
    condition     = aws_cloudwatch_event_rule.schedule.state != "DISABLED"
    error_message = "The schedule is switched off."
  }
  assert {
    condition = (
      aws_cloudwatch_event_target.schedule.rule == aws_cloudwatch_event_rule.schedule.name &&
      aws_cloudwatch_event_target.schedule.arn == aws_lambda_function.cleanup.arn
    )
    error_message = "The schedule has to call the Lambda."
  }
  assert {
    condition = (
      aws_lambda_permission.schedule.action == "lambda:InvokeFunction" &&
      aws_lambda_permission.schedule.principal == "events.amazonaws.com" &&
      aws_lambda_permission.schedule.source_arn == aws_cloudwatch_event_rule.schedule.arn &&
      aws_lambda_permission.schedule.function_name == aws_lambda_function.cleanup.function_name
    )
    error_message = "EventBridge has to be allowed to call the Lambda."
  }
}

run "the_lambda_can_do_its_work" {
  assert {
    condition     = strcontains(aws_iam_role.cleanup.assume_role_policy, "lambda.amazonaws.com") && aws_lambda_function.cleanup.role == aws_iam_role.cleanup.arn
    error_message = "The Lambda has to run as its role."
  }
  assert {
    condition     = aws_iam_role_policy.cleanup.policy == jsonencode(local.policy)
    error_message = "The role has to get the policy that the other tests look at."
  }
  assert {
    condition     = anytrue([for s in local.policy.Statement : s.Effect == "Allow" && length(setsubtract(["logs:CreateLogStream", "logs:PutLogEvents"], flatten([s.Action]))) == 0])
    error_message = "Without a log nobody can see why a run failed."
  }
  # make cleanup builds one file for ARM Linux, called bootstrap.
  assert {
    condition     = aws_lambda_function.cleanup.architectures == tolist(["arm64"]) && aws_lambda_function.cleanup.runtime == "provided.al2023" && data.archive_file.lambda.output_file_mode == "0755"
    error_message = "The binary can't run like that."
  }
  assert {
    condition     = aws_lambda_function.cleanup.timeout >= 120
    error_message = "A pass makes at least one call for everything there is, and AWS slows them down."
  }
}
