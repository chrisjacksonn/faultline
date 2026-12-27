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

override_data {
  target = data.aws_region.current
  values = { region = "us-east-2" }
}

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

# The runs above say what the Lambda must not do, and a policy that allows
# nothing passes all of those. Then every forgotten database stays.
run "may_delete_everything_that_is_ours" {
  assert {
    condition = alltrue([
      for a in local.delete_actions : anytrue([
        for s in local.policy.Statement :
        s.Effect == "Allow" && contains(flatten([s.Action]), a) && contains(flatten([s.Resource]), "*") &&
        jsonencode(try(s.Condition, null)) == jsonencode({
          StringEquals = { "aws:ResourceTag/project" = "faultline" }
          Null         = { "aws:ResourceTag/delete-after" = "false" }
        })
      ])
    ])
    error_message = "A delete isn't allowed on our own things."
  }
  # S3 ignores the tags of a bucket, so a condition on them refuses everything.
  assert {
    condition = alltrue([
      for a, arn in {
        "s3:ListBucketVersions"  = "arn:aws:s3:::faultline-aurora-logs"
        "s3:DeleteObject"        = "arn:aws:s3:::faultline-aurora-logs/runs/main/logs/1.jsonl.gz"
        "s3:DeleteObjectVersion" = "arn:aws:s3:::faultline-aurora-logs/runs/main/logs/1.jsonl.gz"
        "s3:DeleteBucket"        = "arn:aws:s3:::faultline-aurora-logs"
        } : anytrue([
          for s in local.policy.Statement :
          s.Effect == "Allow" && contains(flatten([s.Action]), a) && try(s.Condition, null) == null &&
          anytrue([for r in flatten([s.Resource]) : can(regex("^${replace(r, "*", ".*")}$", arn))])
      ])
    ])
    error_message = "A bucket of ours can't be emptied and deleted."
  }
  assert {
    condition = alltrue([
      for a in distinct(flatten(local.policy.Statement[*].Action)) : anytrue([
        for s in local.policy.Statement :
        s.Effect == "Allow" && contains(flatten([s.Action]), a) && contains(flatten([s.Resource]), "*") && try(s.Condition, null) == null
      ])
      if can(regex("^(ec2|iam|tag):(Describe|Get|List)", a))
    ])
    error_message = "The Lambda can't see what there is, and it deletes nothing from half a list."
  }
  assert {
    condition = alltrue([
      for s in local.policy.Statement :
      jsonencode(try(s.Condition, null)) == jsonencode({ StringEquals = { "aws:ResourceTag/stack" = "cleanup" } }) if s.Effect != "Allow"
    ])
    error_message = "More is denied than touching the cleanup itself."
  }
  # The log group that Lambda writes to has its name from the function.
  assert {
    condition = (
      aws_cloudwatch_log_group.lambda.name == "/aws/lambda/${aws_lambda_function.cleanup.function_name}" &&
      anytrue([
        for s in local.policy.Statement :
        s.Effect == "Allow" && contains(flatten([s.Action]), "logs:PutLogEvents") && contains(flatten([s.Resource]), "${aws_cloudwatch_log_group.lambda.arn}:*")
      ])
    )
    error_message = "What the Lambda says ends up nowhere, or in a log that's kept forever."
  }
}

# Starting a database makes it cost money again, so only one that's about to be
# deleted may be started.
run "only_starts_what_it_may_delete" {
  assert {
    condition = [
      for s in local.policy.Statement : jsonencode(try(s.Condition, null))
      if contains(flatten([s.Action]), "rds:StartDBCluster")
    ] == [jsonencode(local.ours)]
    error_message = "A stopped cluster has to be started to be deleted, and nothing else may be."
  }
}

run "can_be_put_up_in_more_than_one_region" {
  assert {
    condition     = aws_iam_role.cleanup.name == "faultline-cleanup-us-east-2"
    error_message = "Role names are shared by all regions, so this one has to say which region it's for."
  }
}
