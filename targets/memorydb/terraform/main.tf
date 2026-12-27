# One shard of MemoryDB with Valkey, a primary and a replica, and the runner that
# crashes it.

locals {
  port = 6379

  database = {
    target   = "memorydb"
    setup    = "default"
    endpoint = "${aws_memorydb_cluster.this.cluster_endpoint[0].address}:${local.port}"
    tls      = true
    ids      = { cluster = aws_memorydb_cluster.this.name }
  }

  # What the crash and its lookups call. DescribeEvents and LookupEvents can't be
  # limited to one cluster.
  crash_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = ["memorydb:DescribeClusters", "memorydb:FailoverShard"]
        Resource = aws_memorydb_cluster.this.arn
      },
      {
        Effect   = "Allow"
        Action   = ["memorydb:DescribeEvents", "cloudtrail:LookupEvents"]
        Resource = "*"
      },
    ]
  })
}

module "runner" {
  source       = "../../../infra/runner"
  stack        = var.stack
  db_port      = local.port
  crash_policy = local.crash_policy
  databases    = { main = local.database }
}

resource "aws_memorydb_subnet_group" "this" {
  name       = var.stack
  subnet_ids = module.runner.db_subnet_ids
}

# The default group can't be changed, so the eviction policy gets its own.
resource "aws_memorydb_parameter_group" "this" {
  name   = var.stack
  family = "memorydb_valkey7"

  parameter {
    name  = "maxmemory-policy"
    value = "noeviction"
  }
}

resource "aws_memorydb_cluster" "this" {
  name           = var.stack
  engine         = "valkey"
  engine_version = "7.3"
  node_type      = "db.t4g.small" # the smallest there is

  num_shards             = 1
  num_replicas_per_shard = 1
  parameter_group_name   = aws_memorydb_parameter_group.this.name
  subnet_group_name      = aws_memorydb_subnet_group.this.name
  security_group_ids     = [module.runner.db_security_group_id]
  port                   = local.port

  # No password: only the runner can reach the port.
  acl_name    = "open-access"
  tls_enabled = true

  # No snapshots, so there's nothing to leave behind.
  snapshot_retention_limit   = 0
  snapshot_window            = "06:00-07:00" # UTC
  maintenance_window         = "sun:08:00-sun:09:00"
  auto_minor_version_upgrade = false
}
