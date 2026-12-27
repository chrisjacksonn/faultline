output "vpc_id" {
  description = "The network everything in the stack is in."
  value       = aws_vpc.this.id
}

output "db_subnet_ids" {
  description = "Subnets for the databases, one in each of three zones. They have no route to the internet."
  value       = [for s in aws_subnet.db : s.id]
}

output "db_security_group_id" {
  description = "Put this on every database. It lets in the runner on db_port and nobody else."
  value       = aws_security_group.db.id
}

output "zones" {
  description = "The three zones the database subnets are in."
  value       = local.zones
}

output "runner_instance_id" {
  description = "The server that runs faultline. Send it commands through Session Manager."
  value       = aws_instance.runner.id
}

output "runner_zone" {
  description = "The zone the runner is in, because results have to say where the client was."
  value       = aws_instance.runner.availability_zone
}

output "log_bucket" {
  description = "Where the runner copies its finished logs and results."
  value       = aws_s3_bucket.logs.id
}
