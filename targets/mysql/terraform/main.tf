# RDS for MySQL with a standby in another zone, and the runner that tests it.

locals {
  name = "faultline-${var.stack}"
  port = 3306

  # These times are UTC. They're written down so that AWS doesn't pick times of
  # its own, and no run should be going on during them.
  backup_window      = "17:00-17:30"
  maintenance_window = "mon:18:00-mon:18:30"

  # What the runner may ask RDS to do to this instance.
  crash_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = ["rds:RebootDBInstance", "rds:DescribeDBInstances"]
        Resource = aws_db_instance.this.arn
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
      target   = "mysql"
      setup    = "default"
      endpoint = aws_db_instance.this.endpoint
      user     = aws_db_instance.this.username
      password = aws_db_instance.this.password
      database = aws_db_instance.this.db_name
      ids      = { instance = aws_db_instance.this.identifier }
    }
  }
}

resource "aws_db_subnet_group" "this" {
  name       = local.name
  subnet_ids = module.runner.db_subnet_ids
}

resource "aws_db_parameter_group" "this" {
  name   = local.name
  family = "mysql8.4"

  # MySQL blocks a computer after this many broken connections, 100 unless
  # told otherwise. Writers that keep trying while it recovers would get there.
  parameter {
    name  = "max_connect_errors"
    value = "1000000"
  }

  parameter {
    name  = "require_secure_transport"
    value = "1"
  }

  # Nothing that changes what a commit promises is set here, so the test runs
  # with AWS's defaults for those. SetUp checks them.
}

resource "aws_db_instance" "this" {
  identifier     = local.name
  engine         = "mysql"
  engine_version = "8.4.13"
  # An old version must fail to start rather than cost extra.
  engine_lifecycle_support = "open-source-rds-extended-support-disabled"
  instance_class           = "db.t4g.micro"
  multi_az                 = true

  storage_type      = "gp3"
  allocated_storage = 20
  storage_encrypted = true

  db_name = "faultline"
  # Logs leave this name out, so it can't be a word that belongs in them.
  username = "crashtester"
  # A password nobody has to choose. uuid() is different on every plan, so only
  # the first one is kept. It's in the state file, which is never committed.
  password = uuid()
  port     = local.port

  db_subnet_group_name   = aws_db_subnet_group.this.name
  vpc_security_group_ids = [module.runner.db_security_group_id]
  parameter_group_name   = aws_db_parameter_group.this.name
  publicly_accessible    = false

  # No days of backups would turn the binary log off too, and commits would
  # then be cheaper than most people's.
  backup_retention_period = 1
  backup_window           = local.backup_window
  maintenance_window      = local.maintenance_window

  auto_minor_version_upgrade = false

  # So that terraform destroy works first time and leaves nothing behind.
  deletion_protection      = false
  skip_final_snapshot      = true
  delete_automated_backups = true
  apply_immediately        = true

  lifecycle {
    ignore_changes = [password]
  }
}
