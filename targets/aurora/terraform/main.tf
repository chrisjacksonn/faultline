# Aurora PostgreSQL with a writer and one reader in another zone, and the runner
# that tests it.

locals {
  name = "faultline-${var.stack}"
  port = 5432

  # These times are UTC. They're written down so that AWS doesn't pick times of
  # its own, and no run should be going on during them.
  backup_window      = "17:00-17:30"
  maintenance_window = "mon:18:00-mon:18:30"

  # What the runner may ask RDS to do to this cluster. Crashing with SQL needs
  # no permission.
  crash_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = ["rds:FailoverDBCluster", "rds:DescribeDBClusters", "rds:DescribeDBInstances"]
        Resource = concat([aws_rds_cluster.this.arn], aws_rds_cluster_instance.this[*].arn)
      },
      {
        Effect   = "Allow"
        Action   = "rds:DescribeEvents"
        Resource = "*" # AWS doesn't let this one be narrowed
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
      target   = "aurora"
      setup    = "default"
      endpoint = "${aws_rds_cluster.this.endpoint}:${local.port}"
      user     = aws_rds_cluster.this.master_username
      password = aws_rds_cluster.this.master_password
      database = aws_rds_cluster.this.database_name
      ids      = { cluster = aws_rds_cluster.this.cluster_identifier }
    }
  }
}

resource "aws_db_subnet_group" "this" {
  name       = local.name
  subnet_ids = module.runner.db_subnet_ids
}

resource "aws_rds_cluster" "this" {
  cluster_identifier = local.name
  engine             = "aurora-postgresql"
  engine_version     = "17.11"
  # An old version must fail to start rather than cost extra.
  engine_lifecycle_support = "open-source-rds-extended-support-disabled"

  database_name = "faultline"
  # Logs leave this name out, so it can't be a word that belongs in them.
  master_username = "crashtester"
  # A password nobody has to choose. uuid() is different on every plan, so only
  # the first one is kept. It's in the state file, which is never committed.
  master_password = uuid()
  port            = local.port

  db_subnet_group_name   = aws_db_subnet_group.this.name
  vpc_security_group_ids = [module.runner.db_security_group_id]
  storage_encrypted      = true
  # storage_type is left out, which means Standard: what most people run.

  backup_retention_period      = 1 # the least Aurora allows
  preferred_backup_window      = local.backup_window
  preferred_maintenance_window = local.maintenance_window

  # So that terraform destroy works first time and keeps no snapshot or backups.
  deletion_protection      = false
  skip_final_snapshot      = true
  delete_automated_backups = true
  apply_immediately        = true

  lifecycle {
    ignore_changes = [master_password]
  }
}

resource "aws_rds_cluster_instance" "this" {
  count = 2

  identifier         = "${local.name}-${count.index + 1}"
  cluster_identifier = aws_rds_cluster.this.id
  engine             = aws_rds_cluster.this.engine
  engine_version     = aws_rds_cluster.this.engine_version
  instance_class     = "db.t4g.medium"
  # Two zones, so that a failover has to cross from one to the other.
  availability_zone    = module.runner.zones[count.index]
  db_subnet_group_name = aws_db_subnet_group.this.name
  publicly_accessible  = false

  auto_minor_version_upgrade   = false
  preferred_maintenance_window = local.maintenance_window
  apply_immediately            = true
}
