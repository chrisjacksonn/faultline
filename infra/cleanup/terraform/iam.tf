# What the Lambda may do. It follows the same rules as the code, so that a bug
# can't delete more than our own forgotten things.

resource "aws_iam_role" "cleanup" {
  name = "faultline-cleanup"

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "lambda.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

locals {
  # Ours, and with a deadline.
  ours = {
    StringEquals = { "aws:ResourceTag/project" = "faultline" }
    Null         = { "aws:ResourceTag/delete-after" = "false" }
  }

  delete_actions = [
    "ec2:DeleteInternetGateway",
    "ec2:DeleteNetworkInterface",
    "ec2:DeleteRouteTable",
    "ec2:DeleteSecurityGroup",
    "ec2:DeleteSubnet",
    "ec2:DeleteVolume",
    "ec2:DeleteVpc",
    "ec2:DeleteVpcEndpoints",
    "ec2:DetachInternetGateway",
    "ec2:RevokeSecurityGroupEgress",
    "ec2:RevokeSecurityGroupIngress",
    "ec2:TerminateInstances",
    "elasticache:DeleteCacheCluster",
    "elasticache:DeleteCacheParameterGroup",
    "elasticache:DeleteCacheSubnetGroup",
    "elasticache:DeleteReplicationGroup",
    "elasticache:DeleteSnapshot",
    "elasticache:DeleteUser",
    "elasticache:DeleteUserGroup",
    "fis:DeleteExperimentTemplate",
    "iam:DeleteInstanceProfile",
    "iam:DeleteRole",
    "iam:DeleteRolePolicy",
    "iam:DetachRolePolicy",
    "iam:RemoveRoleFromInstanceProfile",
    "logs:DeleteLogGroup",
    "memorydb:DeleteACL",
    "memorydb:DeleteCluster",
    "memorydb:DeleteParameterGroup",
    "memorydb:DeleteSnapshot",
    "memorydb:DeleteSubnetGroup",
    "memorydb:DeleteUser",
    "rds:DeleteDBCluster",
    "rds:DeleteDBClusterParameterGroup",
    "rds:DeleteDBClusterSnapshot",
    "rds:DeleteDBInstance",
    "rds:DeleteDBParameterGroup",
    "rds:DeleteDBSnapshot",
    "rds:DeleteDBSubnetGroup",
    "ssm:DeleteParameter",
  ]

  # S3 only looks at a bucket's tags if the bucket is set up for that, so
  # buckets are limited by name. The code still checks the tags.
  bucket_actions = [
    "s3:DeleteBucket",
    "s3:DeleteObject",
    "s3:DeleteObjectVersion",
    "s3:ListBucketVersions",
  ]

  policy = {
    Version = "2012-10-17"
    Statement = [
      {
        Sid    = "Look"
        Effect = "Allow"
        Action = [
          "ec2:DescribeInternetGateways",
          "ec2:DescribeSecurityGroupRules",
          "iam:GetInstanceProfile",
          "iam:ListAttachedRolePolicies",
          "iam:ListInstanceProfiles",
          "iam:ListInstanceProfilesForRole",
          "iam:ListInstanceProfileTags",
          "iam:ListRolePolicies",
          "iam:ListRoles",
          "iam:ListRoleTags",
          "tag:GetResources",
        ]
        Resource = "*"
      },
      {
        Sid       = "Delete"
        Effect    = "Allow"
        Action    = local.delete_actions
        Resource  = "*"
        Condition = local.ours
      },
      {
        # AWS lists a snapshot as required for this call, even when none is
        # made. Alone this allows nothing: the cluster has to be allowed too.
        Sid      = "DeleteClusterWithoutSnapshot"
        Effect   = "Allow"
        Action   = ["rds:DeleteDBCluster"]
        Resource = ["arn:aws:rds:*:*:cluster-snapshot:*"]
      },
      {
        Sid      = "DeleteBuckets"
        Effect   = "Allow"
        Action   = local.bucket_actions
        Resource = ["arn:aws:s3:::faultline-*", "arn:aws:s3:::faultline-*/*"]
      },
      {
        Sid       = "NeverItself"
        Effect    = "Deny"
        Action    = local.delete_actions
        Resource  = "*"
        Condition = { StringEquals = { "aws:ResourceTag/stack" = "cleanup" } }
      },
      {
        Sid      = "Log"
        Effect   = "Allow"
        Action   = ["logs:CreateLogStream", "logs:PutLogEvents"]
        Resource = "${aws_cloudwatch_log_group.lambda.arn}:*"
      },
    ]
  }
}

resource "aws_iam_role_policy" "cleanup" {
  name   = "cleanup"
  role   = aws_iam_role.cleanup.id
  policy = jsonencode(local.policy)
}
