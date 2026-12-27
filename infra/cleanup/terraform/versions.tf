terraform {
  required_version = ">= 1.15"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
    archive = {
      source  = "hashicorp/archive"
      version = "~> 2.0"
    }
  }
}

locals {
  # No delete-after: the cleanup never deletes itself.
  tags = {
    project = "faultline"
    stack   = "cleanup"
  }
}

# The region comes from the AWS login. The Lambda cleans up the region it runs
# in, so it has to be the one the databases are in.
provider "aws" {
  default_tags {
    tags = local.tags
  }
}
