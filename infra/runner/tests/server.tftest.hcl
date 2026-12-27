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

# With standard credits, AWS slows down a server that has been busy for a while. The
# writes would wait on the runner then, and that would be counted as downtime of the
# database. So T4g's own default has to stay, although the extra CPU costs a little.
run "it_is_never_slowed_down" {
  command = plan

  assert {
    condition     = alltrue([for c in aws_instance.runner.credit_specification : c.cpu_credits == "unlimited"])
    error_message = "Without unlimited CPU credits, a slow runner looks like a database that's down."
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

run "session_manager_can_reach_it" {
  command = plan

  assert {
    condition     = aws_instance.runner.associate_public_ip_address && aws_instance.runner.iam_instance_profile == aws_iam_instance_profile.runner.name
    error_message = "Without a public address and its role, nobody can reach the server."
  }
}

run "the_server_as_it_is_first_made" {
  override_data {
    target = data.aws_ssm_parameter.ami
    values = { value = "ami-first" }
  }

  # An older server never runs a new script, because user data is for the first boot.
  assert {
    condition     = aws_instance.runner.user_data_replace_on_change
    error_message = "A change in server/ needs a new server."
  }
}

run "a_newer_image_leaves_it_alone" {
  override_data {
    target = data.aws_ssm_parameter.ami
    values = { value = "ami-newer" }
  }

  assert {
    condition     = nonsensitive(aws_instance.runner.ami) == "ami-first"
    error_message = "Amazon publishes an image every few weeks, and that may not replace a server that's running a batch."
  }
}
