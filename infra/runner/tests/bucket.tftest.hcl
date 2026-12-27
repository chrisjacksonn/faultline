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
