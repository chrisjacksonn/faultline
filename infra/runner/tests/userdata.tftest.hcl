# Applying to the pretend provider is what fills in the bucket's name.
mock_provider "aws" {
  mock_data "aws_availability_zones" {
    defaults = { names = ["us-east-2a", "us-east-2b", "us-east-2c"] }
  }

  mock_data "aws_region" {
    defaults = { region = "us-east-2" }
  }
}

variables {
  stack        = "test"
  db_port      = 5432
  crash_policy = "{\"Version\":\"2012-10-17\",\"Statement\":[]}"

  databases = {
    main = { target = "aurora", setup = "default", endpoint = "db.example.com:5432", password = "not-a-real-one" }
  }
}

run "the_server_gets_its_scripts_and_no_secrets" {
  assert {
    condition     = contains([for f in yamldecode(aws_instance.runner.user_data).write_files : f.path], "/usr/local/bin/faultline-start")
    error_message = "User data has to write the scripts."
  }

  assert {
    condition     = one([for f in yamldecode(aws_instance.runner.user_data).write_files : f.content if f.path == "/etc/faultline.env"]) == "STACK=test\nBUCKET=${aws_s3_bucket.logs.id}\nAWS_REGION=us-east-2\n"
    error_message = "The scripts need the stack, the bucket and the region."
  }

  assert {
    condition     = !strcontains(aws_instance.runner.user_data, "not-a-real-one") && !strcontains(aws_instance.runner.user_data, "db.example.com")
    error_message = "No password or address may end up in user data."
  }

  assert {
    condition     = length(aws_instance.runner.user_data) < 16384
    error_message = "EC2 takes 16 KB of user data at most."
  }
}

# The container tests put the files in place by hand, so only this one sees
# whether the real server gets them.
run "every_file_arrives_and_copying_starts" {
  assert {
    condition = alltrue([
      for name in fileset(path.module, "server/*") : anytrue([
        for f in yamldecode(aws_instance.runner.user_data).write_files :
        basename(f.path) == basename(name) && f.content == file(name) && f.permissions == (startswith(f.content, "#!") ? "0755" : "0644")
      ])
    ])
    error_message = "Every file in server/ has to end up on the server unchanged, and the scripts have to be executable."
  }

  assert {
    condition     = contains(yamldecode(aws_instance.runner.user_data).runcmd, "systemctl enable --now faultline-sync.timer")
    error_message = "Without the timer, a long batch leaves no logs in the bucket until it ends."
  }
}
