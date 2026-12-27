# What the server does the first time it boots: put the files from server/ in
# place, start copying logs to the bucket and download faultline.
locals {
  scripts = ["faultline-fetch", "faultline-start", "faultline-sync"]
  units   = ["faultline-sync.service", "faultline-sync.timer"]

  files = concat(
    [for name in local.scripts : {
      path        = "/usr/local/bin/${name}"
      permissions = "0755"
      content     = file("${path.module}/server/${name}")
    }],
    [for name in local.units : {
      path        = "/etc/systemd/system/${name}"
      permissions = "0644"
      content     = file("${path.module}/server/${name}")
    }],
    [{
      path        = "/etc/faultline.env"
      permissions = "0644"
      content     = "STACK=${var.stack}\nBUCKET=${aws_s3_bucket.logs.id}\nAWS_REGION=${data.aws_region.current.region}\n"
    }],
  )

  user_data = "#cloud-config\n${yamlencode({
    write_files = local.files
    runcmd = [
      "mkdir -p /var/lib/faultline",
      "systemctl daemon-reload",
      "systemctl enable --now faultline-sync.timer",
      "faultline-fetch",
    ]
  })}"
}
