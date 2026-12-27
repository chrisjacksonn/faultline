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

# The interface gets its tags one by one, so each needs its own value. One deadline
# that can't be read makes the cleanup leave the whole stack alone, and then nothing
# stops the bill.
run "the_interface_has_the_right_values" {
  assert {
    condition = alltrue([
      for name in ["project", "stack", "delete-after"] : (
        aws_ec2_tag.interface[name].key == name &&
        aws_ec2_tag.interface[name].value == data.aws_default_tags.this.tags[name] &&
        aws_ec2_tag.interface[name].resource_id == aws_instance.runner.primary_network_interface_id
      )
    ])
    error_message = "The server's network interface needs each tag with its own value."
  }
}
