mock_provider "aws" {
  mock_data "aws_availability_zones" {
    defaults = { names = ["us-east-2a", "us-east-2b", "us-east-2c"] }
  }

  mock_resource "aws_s3_bucket" {
    defaults = { arn = "arn:aws:s3:::faultline-test-logs" }
  }
}

variables {
  stack        = "test"
  db_port      = 5432
  databases    = {}
  crash_policy = "{\"Version\":\"2012-10-17\",\"Statement\":[]}"
}

# The container tests put the binary in the bucket by hand, and the bucket there
# asks nobody for permission. So this compares the scripts with the Terraform.
run "the_scripts_and_the_bucket_agree" {
  assert {
    condition     = toset(flatten(regexall("s3://\\$BUCKET/(bin/[a-z0-9.]+)", file("server/faultline-fetch")))) == toset([aws_s3_object.binary.key, aws_s3_object.binary_sum.key])
    error_message = "The server has to download the binary and the checksum that Terraform uploads."
  }

  assert {
    condition = toset(flatten([for script in fileset(path.module, "server/faultline-*") : regexall("s3://\\$BUCKET/([a-z]+)", file(script))])) == toset(flatten([
      for s in jsondecode(aws_iam_role_policy.runner.policy).Statement :
      regexall("^arn:aws:s3:::faultline-test-logs/([a-z]+)/\\*$", s.Resource) if contains(flatten([s.Action]), "s3:GetObject")
    ]))
    error_message = "The server may only read bin and runs, and its scripts have to use the same folders."
  }

  assert {
    condition     = one([for s in jsondecode(aws_iam_role_policy.runner.policy).Statement : s.Resource if contains(flatten([s.Action]), "s3:ListBucket")]) == "arn:aws:s3:::faultline-test-logs"
    error_message = "A list belongs to the bucket, not to the files in it. Without it, no batch starts."
  }
}
