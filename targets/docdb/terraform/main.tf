# DocumentDB with a primary and a replica in two zones, and the runner that
# tests it.

locals {
  name = "faultline-${var.stack}"
  port = 27017

  # These times are UTC. They're written down so that AWS doesn't pick times of
  # its own, and no run should be going on during them.
  backup_window      = "19:00-19:30"
  maintenance_window = "mon:20:00-mon:20:30"

  # What the runner may ask AWS about this cluster. DocumentDB's actions are
  # the RDS ones.
  crash_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect = "Allow"
        Action = ["rds:FailoverDBCluster", "rds:DescribeDBClusters"]
        # The failover names an instance, so it needs those too.
        Resource = concat([aws_docdb_cluster.this.arn], aws_docdb_cluster_instance.this[*].arn)
      },
      {
        Effect   = "Allow"
        Action   = ["rds:DescribeDBInstances", "rds:DescribeEvents"]
        Resource = "*" # AWS doesn't let these be narrowed
      },
    ]
  })
}

module "runner" {
  source       = "../../../infra/runner"
  stack        = var.stack
  db_port      = local.port
  crash_policy = local.crash_policy
  databases = {
    main = {
      target   = "docdb"
      setup    = "default"
      endpoint = "${aws_docdb_cluster.this.endpoint}:${local.port}"
      user     = aws_docdb_cluster.this.master_username
      password = aws_docdb_cluster.this.master_password
      database = "faultline"
      ids      = { cluster = aws_docdb_cluster.this.cluster_identifier }
    }
  }
}

# DocumentDB wants exactly three zones, which is what the runner's network has.
resource "aws_docdb_subnet_group" "this" {
  name       = local.name
  subnet_ids = module.runner.db_subnet_ids
}

resource "aws_docdb_cluster" "this" {
  cluster_identifier = local.name
  engine             = "docdb"
  # "8.0" would mean whatever the newest patch is on the day.
  engine_version = "8.0.3"
  # Standard storage charges for each I/O. It's what a cluster has unless asked.
  storage_type = "standard"

  # Logs leave this name out, so it can't be a word that belongs in them.
  master_username = "crashtester"
  # A password nobody has to choose. uuid() is different on every plan, so only
  # the first one is kept. It's in the state file, which is never committed.
  master_password = uuid()
  port            = local.port

  db_subnet_group_name   = aws_docdb_subnet_group.this.name
  vpc_security_group_ids = [module.runner.db_security_group_id]
  storage_encrypted      = true

  backup_retention_period      = 1 # the least DocumentDB allows
  preferred_backup_window      = local.backup_window
  preferred_maintenance_window = local.maintenance_window

  # So that terraform destroy works first time. Without skip_final_snapshot it
  # fails.
  deletion_protection = false
  skip_final_snapshot = true
  apply_immediately   = true

  lifecycle {
    ignore_changes = [master_password]
  }
}

resource "aws_docdb_cluster_instance" "this" {
  count = 2

  identifier         = "${local.name}-${count.index + 1}"
  cluster_identifier = aws_docdb_cluster.this.id
  instance_class     = "db.t4g.medium"
  # Two zones, so that a failover has to cross from one to the other.
  availability_zone = module.runner.zones[count.index]

  auto_minor_version_upgrade   = false
  preferred_maintenance_window = local.maintenance_window
  apply_immediately            = true
}
