terraform {
  required_version = ">= 1.15"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = ">= 6.60, < 7.0" # 6.60 added durability
    }
  }
}

# The region comes from the AWS login. Every apply gives the whole stack 4 more
# hours, and so does every finished crash.
provider "aws" {
  default_tags {
    tags = {
      project      = "faultline"
      stack        = var.stack
      delete-after = timeadd(plantimestamp(), "4h")
    }
  }
}
