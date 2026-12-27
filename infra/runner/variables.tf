variable "stack" {
  description = "The stack tag, and the start of every name. Lower case letters, digits and hyphens, 20 at most."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9]*(-[a-z0-9]+)*$", var.stack)) && length(var.stack) <= 20
    error_message = "Use lower case letters, digits and single hyphens, start with a letter, and stay within 20 characters."
  }
}

variable "db_port" {
  description = "The port the database listens on. Only the runner may connect to it."
  type        = number
}

variable "databases" {
  description = "How to reach each database in this stack, by a short name. Each one becomes a core.Config in the encrypted SSM parameter /faultline/<stack>/<name>."
  type = map(object({
    target   = string
    setup    = string
    endpoint = string # host:port
    user     = optional(string, "")
    password = optional(string, "")
    database = optional(string, "")
    tls      = optional(bool, true)
    ids      = optional(map(string), {})
  }))
  sensitive = true
}

variable "crash_policy" {
  description = "An IAM policy in JSON with the AWS calls that this database's crash commands and lookups need, and nothing more."
  type        = string
}

variable "binary" {
  description = "The faultline binary for ARM Linux, made by make runner."
  type        = string
  default     = null # bin/faultline-linux-arm64 at the top of the repo
}
