mock_provider "aws" {
  mock_data "aws_availability_zones" {
    defaults = { names = ["us-east-2a", "us-east-2b", "us-east-2c"] }
  }
}

variables {
  stack        = "test"
  db_port      = 5432
  databases    = {}
  crash_policy = "{\"Version\":\"2012-10-17\",\"Statement\":[]}"
}

run "destroy_works_with_files_in_the_bucket" {
  command = plan

  assert {
    condition     = aws_s3_bucket.logs.force_destroy
    error_message = "A bucket with logs in it has to be destroyable."
  }
}

# The cleanup may only delete buckets by name, because S3 doesn't look at their tags. And
# it terminates a server without turning off any protection first.
run "the_cleanup_can_delete_the_bucket_and_the_server" {
  assert {
    condition     = startswith(aws_s3_bucket.logs.bucket_prefix, one(regex("\"arn:aws:s3:::([a-z-]+)\\*\"", file("../cleanup/terraform/iam.tf"))))
    error_message = "The cleanup may not delete a bucket with this name."
  }

  assert {
    condition     = !aws_instance.runner.disable_api_termination && !aws_instance.runner.disable_api_stop
    error_message = "A protected server would go on costing money in a stack that somebody forgot."
  }
}

# Any file will do for the binary. The server refuses one that doesn't fit its
# checksum, so both have to change with the file.
run "the_binary_and_its_checksum_belong_together" {
  command = plan

  variables {
    binary = "server/faultline-start"
  }

  assert {
    condition = (
      aws_s3_object.binary.source == var.binary &&
      aws_s3_object.binary.source_hash == filesha256(var.binary) &&
      aws_s3_object.binary_sum.content == "${filesha256(var.binary)}  faultline\n"
    )
    error_message = "A new binary has to be uploaded, together with its own checksum."
  }
}
