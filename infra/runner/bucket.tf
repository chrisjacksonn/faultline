# Holds the binary on its way to the server, and the logs on their way back.
resource "aws_s3_bucket" "logs" {
  bucket_prefix = "faultline-${var.stack}-"
  force_destroy = true # so terraform destroy works with files in it
}

locals {
  binary = coalesce(var.binary, "${path.module}/../../bin/faultline-linux-arm64")
  # Empty before make runner, so that plan and test work without a binary. An
  # apply still fails, because there's no file to upload.
  binary_sum = fileexists(local.binary) ? filesha256(local.binary) : ""
}

resource "aws_s3_object" "binary" {
  bucket      = aws_s3_bucket.logs.id
  key         = "bin/faultline"
  source      = local.binary
  source_hash = local.binary_sum
}

# The server checks its download against this. It's a file rather than part of
# user data, so that a new binary doesn't need a new server.
resource "aws_s3_object" "binary_sum" {
  bucket  = aws_s3_bucket.logs.id
  key     = "bin/faultline.sha256"
  content = "${local.binary_sum}  faultline\n"
}
