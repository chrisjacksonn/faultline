mock_provider "aws" {
  mock_data "aws_availability_zones" {
    defaults = { names = ["us-east-2a", "us-east-2b", "us-east-2c"] }
  }

  mock_data "aws_default_tags" {
    defaults = { tags = { project = "faultline", stack = "test", delete-after = "2027-01-02T15:04:05Z" } }
  }
}

variables {
  stack        = "test"
  db_port      = 5432
  databases    = {}
  crash_policy = "{\"Version\":\"2012-10-17\",\"Statement\":[]}"
}

run "one_small_server" {
  command = plan

  assert {
    condition     = aws_instance.runner.instance_type == "t4g.small" && aws_instance.runner.root_block_device[0].volume_type == "gp3" && aws_instance.runner.root_block_device[0].volume_size == 20
    error_message = "The runner is a t4g.small with 20 GB of gp3."
  }

  assert {
    condition     = aws_instance.runner.metadata_options[0].http_tokens == "required"
    error_message = "Only version 2 of the metadata service."
  }
}

run "the_disk_and_interface_are_tagged" {
  command = plan

  assert {
    condition     = aws_instance.runner.root_block_device[0].tags == data.aws_default_tags.this.tags
    error_message = "The disk needs the same tags as everything else."
  }

  assert {
    condition     = toset(keys(aws_ec2_tag.interface)) == toset(["project", "stack", "delete-after"])
    error_message = "The network interface needs the same tags as everything else."
  }
}
