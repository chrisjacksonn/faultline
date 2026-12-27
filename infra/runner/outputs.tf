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
