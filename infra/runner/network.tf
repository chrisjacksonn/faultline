data "aws_region" "current" {}

data "aws_availability_zones" "available" {
  state = "available"

  filter {
    name   = "opt-in-status"
    values = ["opt-in-not-required"]
  }
}

locals {
  zones = slice(data.aws_availability_zones.available.names, 0, 3)
}

resource "aws_vpc" "this" {
  cidr_block           = "10.0.0.0/16"
  enable_dns_support   = true
  enable_dns_hostnames = true

  tags = { Name = "faultline-${var.stack}" }
}

# The databases. Nothing here can reach the internet or be reached from it.
resource "aws_subnet" "db" {
  for_each = { for i, zone in local.zones : zone => i }

  vpc_id            = aws_vpc.this.id
  availability_zone = each.key
  cidr_block        = cidrsubnet(aws_vpc.this.cidr_block, 8, each.value)

  tags = { Name = "faultline-${var.stack}-db-${each.key}" }
}

resource "aws_security_group" "runner" {
  name        = "faultline-${var.stack}-runner"
  description = "The Faultline runner. Nothing comes in, Session Manager connects outwards."
  vpc_id      = aws_vpc.this.id
}

resource "aws_vpc_security_group_egress_rule" "runner_out" {
  security_group_id = aws_security_group.runner.id
  description       = "AWS itself, and the database"
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "-1"
}

resource "aws_security_group" "db" {
  name        = "faultline-${var.stack}-db"
  description = "The databases under test. Only the runner may connect."
  vpc_id      = aws_vpc.this.id
}

resource "aws_vpc_security_group_ingress_rule" "db_in" {
  security_group_id            = aws_security_group.db.id
  description                  = "The runner"
  referenced_security_group_id = aws_security_group.runner.id
  from_port                    = var.db_port
  to_port                      = var.db_port
  ip_protocol                  = "tcp"
}
