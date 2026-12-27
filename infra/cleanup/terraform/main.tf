# The Lambda that deletes every stack past its delete-after time.

variable "binary" {
  description = "The cleanup Lambda built for ARM Linux and named bootstrap. README.md has the command."
  type        = string
  default     = null # bin/cleanup/bootstrap at the top of the repo
}

data "archive_file" "lambda" {
  type             = "zip"
  source_file      = coalesce(var.binary, "${path.module}/../../../bin/cleanup/bootstrap")
  output_path      = "${path.module}/.terraform/cleanup.zip"
  output_file_mode = "0755"
}

resource "aws_cloudwatch_log_group" "lambda" {
  name              = "/aws/lambda/faultline-cleanup"
  retention_in_days = 7
}

resource "aws_lambda_function" "cleanup" {
  function_name    = "faultline-cleanup"
  role             = aws_iam_role.cleanup.arn
  runtime          = "provided.al2023"
  architectures    = ["arm64"]
  handler          = "bootstrap"
  filename         = data.archive_file.lambda.output_path
  source_code_hash = data.archive_file.lambda.output_base64sha256
  memory_size      = 256
  timeout          = 300

  depends_on = [aws_cloudwatch_log_group.lambda, aws_iam_role_policy.cleanup]
}

# The next run is 15 minutes away, so a failed one isn't tried again in between.
resource "aws_lambda_function_event_invoke_config" "cleanup" {
  function_name          = aws_lambda_function.cleanup.function_name
  maximum_retry_attempts = 0
}

resource "aws_cloudwatch_event_rule" "schedule" {
  name                = "faultline-cleanup"
  schedule_expression = "rate(15 minutes)"
}

resource "aws_cloudwatch_event_target" "schedule" {
  rule = aws_cloudwatch_event_rule.schedule.name
  arn  = aws_lambda_function.cleanup.arn
}

resource "aws_lambda_permission" "schedule" {
  statement_id  = "schedule"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.cleanup.function_name
  principal     = "events.amazonaws.com"
  source_arn    = aws_cloudwatch_event_rule.schedule.arn
}
