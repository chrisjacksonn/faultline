# These tests pretend to be AWS, so they need no account and cost nothing.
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

run "databases_are_out_of_reach" {
  command = plan

  assert {
    condition     = length(aws_subnet.db) == 3 && alltrue([for s in aws_subnet.db : s.map_public_ip_on_launch != true])
    error_message = "The databases need three subnets that hand out no public addresses."
  }

  assert {
    condition     = aws_vpc_security_group_ingress_rule.db_in.cidr_ipv4 == null && aws_vpc_security_group_ingress_rule.db_in.from_port == 5432
    error_message = "Only the runner may reach the database, and only on its port."
  }
}

run "long_names_are_refused" {
  command = plan

  variables {
    stack = "a-name-that-is-much-too-long"
  }

  expect_failures = [var.stack]
}

run "only_the_runner_has_a_way_out" {
  assert {
    condition     = aws_route_table_association.public.subnet_id == aws_subnet.public.id && !contains([for s in aws_subnet.db : s.id], aws_subnet.public.id)
    error_message = "Only the runner's subnet may have a route to the internet."
  }

  assert {
    condition = (
      aws_vpc_security_group_ingress_rule.db_in.referenced_security_group_id == aws_security_group.runner.id &&
      aws_vpc_security_group_ingress_rule.db_in.to_port == 5432 &&
      aws_vpc_security_group_ingress_rule.db_in.cidr_ipv6 == null &&
      aws_vpc_security_group_ingress_rule.db_in.prefix_list_id == null
    )
    error_message = "The runner is the only one that may reach the database, also over IPv6, and only on one port."
  }
}

# infra/cleanup never touches the stack called cleanup, because that's its own. A
# database in it would cost money until somebody notices.
run "the_name_of_the_cleanup_is_refused" {
  command = plan

  variables {
    stack = "cleanup"
  }

  expect_failures = [var.stack]
}
