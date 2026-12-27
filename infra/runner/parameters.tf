# How to reach each database: a core.Config in JSON, encrypted because it holds
# the password. The names aren't secret, only what's in them.
resource "aws_ssm_parameter" "database" {
  for_each = toset(nonsensitive(keys(var.databases)))

  name  = "/faultline/${var.stack}/${each.key}"
  type  = "SecureString"
  value = jsonencode(merge(var.databases[each.key], { stack = var.stack, region = data.aws_region.current.region }))
}
