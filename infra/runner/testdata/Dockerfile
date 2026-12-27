# Amazon Linux 2023 the way the server has it, with systemd as the first process.
FROM amazonlinux:2023
RUN dnf install -y systemd findutils && dnf clean all
CMD ["/usr/lib/systemd/systemd"]
