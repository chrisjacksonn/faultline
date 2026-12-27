# ElastiCache replication groups with one shard, a primary and a replica in
# another zone, and the runner that tests them.

locals {
  port = 6379

  # UTC. It's written down so that AWS doesn't pick a time of its own, and no
  # run should be going on during it.
  maintenance_window = "mon:18:00-mon:19:00"

  # What each setup is made of. The tool checks the durability that is really in
  # effect before every run. Redis OSS has no durability setting, and the micro
  # nodes can't be durable, so those are left alone.
  setups = {
    redis        = { engine = "redis", version = "7.1", node = "cache.t4g.micro", durability = null }
    valkey       = { engine = "valkey", version = "9.0", node = "cache.t4g.micro", durability = null }
    valkey-async = { engine = "valkey", version = "9.0", node = "cache.m6g.large", durability = "async" }
    valkey-sync  = { engine = "valkey", version = "9.0", node = "cache.m6g.large", durability = "sync" }
    valkey-large = { engine = "valkey", version = "9.0", node = "cache.m6g.large", durability = "disabled" }
  }
  families = { redis = "redis7", valkey = "valkey9" }

  clusters = { for name, setup in var.clusters : name => merge(local.setups[setup], { setup = setup, id = "${var.stack}-${name}" }) }

  # A power cut template names one zone, and the primary can be in any of them.
  power_cuts = {
    for pair in setproduct(keys(var.clusters), module.runner.zones) :
    "${pair[0]}/${pair[1]}" => { cluster = pair[0], zone = pair[1] }
  }

  group_arns = [for g in aws_elasticache_replication_group.this : g.arn]
  fis_arn    = "arn:aws:fis:${data.aws_region.current.region}:${data.aws_caller_identity.current.account_id}"

  # What the runner may ask AWS to do for the two crash types.
  crash_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = ["elasticache:TestFailover", "elasticache:DescribeReplicationGroups"]
        Resource = local.group_arns
      },
      {
        Effect = "Allow"
        Action = "elasticache:DescribeCacheClusters"
        # The nodes are cache clusters named after their group.
        Resource = [for arn in local.group_arns : "${replace(arn, ":replicationgroup:", ":cluster:")}-*"]
      },
      {
        Effect = "Allow"
        Action = "fis:StartExperiment"
        Resource = concat(
          [for t in aws_fis_experiment_template.power_cut : "${local.fis_arn}:experiment-template/${t.id}"],
          ["${local.fis_arn}:experiment/*"],
        )
      },
      {
        Effect   = "Allow"
        Action   = "fis:GetExperiment"
        Resource = "${local.fis_arn}:experiment/*"
      },
      {
        # AWS doesn't let these be narrowed. The last two count earlier crashes,
        # so that the daily limits are kept.
        Effect   = "Allow"
        Action   = ["elasticache:DescribeEvents", "fis:ListExperiments", "cloudtrail:LookupEvents"]
        Resource = "*"
      },
      {
        # The first experiment in an account makes FIS's own role.
        Effect    = "Allow"
        Action    = "iam:CreateServiceLinkedRole"
        Resource  = "arn:aws:iam::${data.aws_caller_identity.current.account_id}:role/aws-service-role/fis.amazonaws.com/*"
        Condition = { StringEquals = { "iam:AWSServiceName" = "fis.amazonaws.com" } }
      },
    ]
  })
}

# What the tool on the runner is told about each cluster. It's a local so that a
# test can read it.
locals {
  databases = {
    for name, c in local.clusters : name => {
      target   = "elasticache"
      setup    = c.setup
      endpoint = "${aws_elasticache_replication_group.this[name].configuration_endpoint_address}:${local.port}"
      ids = merge(
        { group = c.id },
        { for zone in module.runner.zones : "template-${zone}" => aws_fis_experiment_template.power_cut["${name}/${zone}"].id },
      )
    }
  }
}

data "aws_region" "current" {}

data "aws_caller_identity" "current" {}

module "runner" {
  source       = "../../../infra/runner"
  stack        = var.stack
  db_port      = local.port
  crash_policy = local.crash_policy
  databases    = local.databases
}

resource "aws_elasticache_subnet_group" "this" {
  name       = "faultline-${var.stack}"
  subnet_ids = module.runner.db_subnet_ids
}

# The default parameter groups throw keys away when memory is full, which would
# look like lost writes, and they can't be changed.
resource "aws_elasticache_parameter_group" "this" {
  for_each = toset([for c in local.clusters : c.engine])

  name   = "faultline-${var.stack}-${local.families[each.key]}"
  family = local.families[each.key]

  parameter {
    name  = "cluster-enabled"
    value = "yes"
  }

  parameter {
    name  = "maxmemory-policy"
    value = "noeviction"
  }
}

resource "aws_elasticache_replication_group" "this" {
  for_each = local.clusters

  replication_group_id = each.value.id
  description          = "Faultline, setup ${each.value.setup}"
  engine               = each.value.engine
  engine_version       = each.value.version
  node_type            = each.value.node
  durability           = each.value.durability
  port                 = local.port

  cluster_mode               = "enabled"
  num_node_groups            = 1
  replicas_per_node_group    = 1
  automatic_failover_enabled = true
  multi_az_enabled           = true

  parameter_group_name = aws_elasticache_parameter_group.this[each.value.engine].name
  subnet_group_name    = aws_elasticache_subnet_group.this.name
  security_group_ids   = [module.runner.db_security_group_id]

  transit_encryption_enabled = true
  at_rest_encryption_enabled = true

  # No backups, no final snapshot and no upgrades in the middle of a test.
  snapshot_retention_limit   = 0
  auto_minor_version_upgrade = false
  maintenance_window         = local.maintenance_window
  apply_immediately          = true

  # Only this cluster has this value, so a power cut can't hit a second one.
  tags = {
    faultline-cluster = each.value.id
  }
}

resource "aws_iam_role" "fis" {
  name = "faultline-${var.stack}-fis"

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = "sts:AssumeRole"
      Principal = { Service = "fis.amazonaws.com" }
      Condition = { StringEquals = { "aws:SourceAccount" = data.aws_caller_identity.current.account_id } }
    }]
  })
}

resource "aws_iam_role_policy" "fis" {
  name = "power-cut"
  role = aws_iam_role.fis.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = "elasticache:InterruptClusterAzPower"
        Resource = local.group_arns
      },
      {
        # FIS finds its target with these. They only read, and AWS allows them on
        # everything in its own examples.
        Effect   = "Allow"
        Action   = ["elasticache:DescribeReplicationGroups", "tag:GetResources"]
        Resource = "*"
      },
    ]
  })
}

# Templates are free. FIS can't pick a replication group by its ARN, only by tag.
resource "aws_fis_experiment_template" "power_cut" {
  for_each = local.power_cuts

  description = "Faultline: cut the power to ${local.clusters[each.value.cluster].id} in ${each.value.zone}"
  role_arn    = aws_iam_role.fis.arn

  # On one line, because the cleanup tests read a line that starts with source
  # as the source of a module.
  stop_condition { source = "none" }

  action {
    name      = "cut"
    action_id = "aws:elasticache:replicationgroup-interrupt-az-power"

    # AWS saw the power go 42 and 74 seconds after the start, so a one minute cut
    # could be over before it does anything. The link is in the README.
    parameter {
      key   = "duration"
      value = "PT3M"
    }

    target {
      key   = "ReplicationGroups"
      value = "cluster"
    }
  }

  target {
    name           = "cluster"
    resource_type  = "aws:elasticache:replicationgroup"
    selection_mode = "ALL"

    parameters = {
      availabilityZoneIdentifier = each.value.zone
    }

    resource_tag {
      key   = "faultline-cluster"
      value = local.clusters[each.value.cluster].id
    }
  }

  tags = { Name = "faultline-${each.key}" }
}
