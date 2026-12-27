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

# Session Manager only finds a server that can reach AWS by itself.
run "the_server_has_a_way_out" {
  assert {
    condition     = aws_instance.runner.subnet_id == aws_subnet.public.id && aws_instance.runner.vpc_security_group_ids == toset([aws_security_group.runner.id])
    error_message = "The server belongs in the public subnet and in the security group that the database lets in."
  }

  assert {
    condition     = one([for r in aws_route_table.public.route : r.gateway_id if r.cidr_block == "0.0.0.0/0"]) == aws_internet_gateway.this.id
    error_message = "The public subnet needs a route to the internet."
  }

  assert {
    condition = (
      aws_vpc_security_group_egress_rule.runner_out.security_group_id == aws_security_group.runner.id &&
      aws_vpc_security_group_egress_rule.runner_out.cidr_ipv4 == "0.0.0.0/0" &&
      aws_vpc_security_group_egress_rule.runner_out.ip_protocol == "-1"
    )
    error_message = "A security group made by Terraform lets nothing out until a rule says so."
  }
}

run "the_database_folders_get_the_right_things" {
  assert {
    condition     = output.db_security_group_id == aws_security_group.db.id && aws_vpc_security_group_ingress_rule.db_in.security_group_id == aws_security_group.db.id
    error_message = "The databases need the group that lets the runner in."
  }

  assert {
    condition     = toset([for s in aws_subnet.db : s.availability_zone]) == toset(["us-east-2a", "us-east-2b", "us-east-2c"])
    error_message = "The databases need a subnet in each of three zones, or the standby can't be in another one."
  }

  assert {
    condition     = output.runner_zone == aws_instance.runner.availability_zone
    error_message = "Results have to say where the client was."
  }
}
