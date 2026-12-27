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

# The only deletes without a condition on the tags are S3's, limited by name.
run "only_deletes_our_things_that_have_a_deadline" {
  assert {
    condition = alltrue([
      for s in local.policy.Statement :
      (try(s.Condition.StringEquals["aws:ResourceTag/project"], "") == "faultline" &&
      try(s.Condition.Null["aws:ResourceTag/delete-after"], "") == "false") ||
      alltrue([for r in flatten([s.Resource]) : startswith(r, "arn:aws:s3:::faultline-")])
      if s.Effect == "Allow" && anytrue([for a in s.Action : can(regex(":(Delete|Detach|Remove|Revoke|Terminate)", a))])
    ])
    error_message = "A delete is allowed on things that aren't ours or have no deadline."
  }
  assert {
    condition     = alltrue([for a in local.delete_actions : !strcontains(a, "*")])
    error_message = "No wildcards in what may be deleted."
  }
}
