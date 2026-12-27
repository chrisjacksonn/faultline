variable "stack" {
  description = "The stack tag, and the start of every name."
  type        = string
  default     = "elasticache"
}

variable "clusters" {
  description = "The clusters to create, from a short name to one of the setups in the README. Several run side by side."
  type        = map(string)
  default     = { valkey = "valkey" }

  validation {
    condition     = length(var.clusters) > 0 && alltrue([for setup in values(var.clusters) : contains(["redis", "valkey", "valkey-async", "valkey-sync", "valkey-large"], setup)])
    error_message = "Each cluster needs one of the setups redis, valkey, valkey-async, valkey-sync or valkey-large."
  }

  validation {
    condition     = alltrue([for name in keys(var.clusters) : can(regex("^[a-z0-9]+(-[a-z0-9]+)*$", name)) && length("${var.stack}-${name}") <= 40])
    error_message = "Use lower case letters, digits and single hyphens. The stack and the name together make the group's ID, which can be 40 characters at most."
  }
}
