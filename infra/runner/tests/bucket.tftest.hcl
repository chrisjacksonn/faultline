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
