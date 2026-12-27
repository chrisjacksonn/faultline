# The one subnet with a way out, for the runner. Session Manager and S3 are
# reached over the internet, which saves paying for a NAT gateway or endpoints.
resource "aws_internet_gateway" "this" {
  vpc_id = aws_vpc.this.id

  tags = { Name = "faultline-${var.stack}" }
}

resource "aws_subnet" "public" {
  vpc_id            = aws_vpc.this.id
  availability_zone = local.zones[0]
  cidr_block        = cidrsubnet(aws_vpc.this.cidr_block, 8, 100)

  tags = { Name = "faultline-${var.stack}-public" }
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.this.id

  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.this.id
  }

  tags = { Name = "faultline-${var.stack}-public" }
}

resource "aws_route_table_association" "public" {
  subnet_id      = aws_subnet.public.id
  route_table_id = aws_route_table.public.id
}

resource "aws_iam_role" "runner" {
  name = "faultline-${var.stack}-runner"

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_instance_profile" "runner" {
  name = aws_iam_role.runner.name
  role = aws_iam_role.runner.name
}

# The newest Amazon Linux 2023 for ARM.
data "aws_ssm_parameter" "ami" {
  name = "/aws/service/ami-amazon-linux-latest/al2023-ami-kernel-default-arm64"
}

# The tags the database folder puts on everything.
data "aws_default_tags" "this" {}

resource "aws_instance" "runner" {
  ami                         = data.aws_ssm_parameter.ami.value
  instance_type               = "t4g.small"
  subnet_id                   = aws_subnet.public.id
  vpc_security_group_ids      = [aws_security_group.runner.id]
  associate_public_ip_address = true
  iam_instance_profile        = aws_iam_instance_profile.runner.name

  # User data only runs on the first boot, so a new script needs a new server.
  user_data                   = local.user_data
  user_data_replace_on_change = true

  metadata_options {
    http_tokens = "required"
  }

  root_block_device {
    volume_type = "gp3"
    volume_size = 20
    encrypted   = true
    # Default tags reach the disk by themselves too, but only this can be tested.
    tags = data.aws_default_tags.this.tags
  }

  tags = { Name = "faultline-${var.stack}-runner" }

  # Either of these would make the next apply replace the server, along with
  # whatever it's running or still has on its disk. Amazon publishes a new image
  # every few weeks. And a stopped server has no public address, so Terraform
  # reads that it never got one.
  lifecycle {
    ignore_changes = [ami, associate_public_ip_address]
  }

  # It downloads the binary as it boots, so everything it needs comes first.
  depends_on = [
    aws_route_table_association.public,
    aws_iam_role_policy.runner,
    aws_s3_object.binary,
    aws_s3_object.binary_sum,
  ]
}

# Default tags don't reach the network interface that comes with the server.
resource "aws_ec2_tag" "interface" {
  for_each = data.aws_default_tags.this.tags

  resource_id = aws_instance.runner.primary_network_interface_id
  key         = each.key
  value       = each.value
}
