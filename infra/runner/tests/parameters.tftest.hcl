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

run "one_encrypted_parameter_per_database" {
  command = plan

  assert {
    condition     = aws_ssm_parameter.database["main"].name == "/faultline/test/main" && aws_ssm_parameter.database["main"].type == "SecureString"
    error_message = "Each database gets an encrypted parameter named after the stack and the database."
  }

  assert {
    condition     = jsondecode(nonsensitive(aws_ssm_parameter.database["main"].value)).stack == "test" && jsondecode(nonsensitive(aws_ssm_parameter.database["main"].value)).region == "us-east-2" && jsondecode(nonsensitive(aws_ssm_parameter.database["main"].value)).tls
    error_message = "The stack, the region and TLS have to be filled in."
  }
}

run "odd_database_names_are_refused" {
  command = plan

  variables {
    databases = {
      "Not OK" = { target = "aurora", setup = "default", endpoint = "db.example.com:5432" }
    }
  }

  expect_failures = [var.databases]
}
