# Everything the server may do. There's no AWS managed policy here, because the
# usual one for Session Manager also lets a server read every SSM parameter.
resource "aws_iam_role_policy" "runner" {
  name = "runner"
  role = aws_iam_role.runner.name

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid    = "SessionManagerAndRunCommand"
        Effect = "Allow"
        Action = [
          "ssm:UpdateInstanceInformation",
          "ssmmessages:CreateControlChannel",
          "ssmmessages:CreateDataChannel",
          "ssmmessages:OpenControlChannel",
          "ssmmessages:OpenDataChannel",
          "ec2messages:AcknowledgeMessage",
          "ec2messages:DeleteMessage",
          "ec2messages:FailMessage",
          "ec2messages:GetEndpoint",
          "ec2messages:GetMessages",
          "ec2messages:SendReply",
        ]
        Resource = "*"
      },
      {
        Sid      = "ReadHowToReachItsDatabases"
        Effect   = "Allow"
        Action   = "ssm:GetParameter"
        Resource = "arn:aws:ssm:${data.aws_region.current.region}:*:parameter/faultline/${var.stack}/*"
      },
      {
        Sid      = "DownloadTheBinary"
        Effect   = "Allow"
        Action   = "s3:GetObject"
        Resource = "${aws_s3_bucket.logs.arn}/bin/*"
      },
      {
        Sid      = "CopyLogsToTheBucketAndBack"
        Effect   = "Allow"
        Action   = ["s3:PutObject", "s3:GetObject"]
        Resource = "${aws_s3_bucket.logs.arn}/runs/*"
      },
      {
        Sid      = "CompareWhatIsThereAlready"
        Effect   = "Allow"
        Action   = "s3:ListBucket"
        Resource = aws_s3_bucket.logs.arn
      },
    ]
  })
}

# After every crash faultline moves delete-after on everything in the stack. To
# find it all, it has to list what's tagged. AWS can't narrow these lists.
#
# Writing is narrowed twice: only things tagged with this stack, and only the
# delete-after tag, so the server can't move anything into or out of a stack.
resource "aws_iam_role_policy" "lease" {
  name = "lease"
  role = aws_iam_role.runner.name

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Sid    = "FindTheStack"
        Effect = "Allow"
        Action = [
          "tag:GetResources",
          # Allows nothing alone: the call below for each service is needed too.
          "tag:TagResources",
          "iam:ListRoles",
          "iam:ListRoleTags",
          "iam:ListInstanceProfiles",
          "iam:ListInstanceProfileTags",
        ]
        Resource = "*"
      },
      {
        Sid    = "MoveItsDeadline"
        Effect = "Allow"
        Action = [
          "ec2:CreateTags",
          "elasticache:AddTagsToResource",
          "fis:TagResource",
          "iam:TagInstanceProfile",
          "iam:TagRole",
          "logs:TagResource",
          "memorydb:TagResource",
          "rds:AddTagsToResource",
          "ssm:AddTagsToResource",
        ]
        Resource = "*"
        Condition = {
          StringEquals                = { "aws:ResourceTag/stack" = var.stack }
          "ForAllValues:StringEquals" = { "aws:TagKeys" = "delete-after" }
        }
      },
      # A bucket's tags can't be used in a condition, so this one is named.
      {
        Sid      = "MoveTheBucketsDeadline"
        Effect   = "Allow"
        Action   = ["s3:GetBucketTagging", "s3:PutBucketTagging"]
        Resource = aws_s3_bucket.logs.arn
      },
    ]
  })
}

# The calls that this database's crash commands and lookups need.
resource "aws_iam_role_policy" "crash" {
  name   = "crash"
  role   = aws_iam_role.runner.name
  policy = var.crash_policy
}
