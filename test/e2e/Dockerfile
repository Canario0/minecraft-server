# A Debian 13 machine with systemd and Java 25, for the end to end test of mcsctl. The
# test puts mcsctl and its unit in by hand, as the package will.
FROM debian:13

RUN apt-get update \
	&& DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
		systemd systemd-sysv dbus procps iproute2 login passwd ca-certificates jq \
		openjdk-25-jre-headless \
	&& rm -rf /var/lib/apt/lists/* \
	&& systemctl mask getty.target console-getty.service systemd-firstboot.service

# Docker mounts the cgroups read-only unless the container is privileged, and systemd
# has to write there. With CAP_SYS_ADMIN and a cgroup namespace of its own, it can.
RUN printf '#!/bin/sh\nmount -o remount,rw /sys/fs/cgroup || exit 1\nexec /sbin/init\n' >/sbin/e2e-init \
	&& chmod 755 /sbin/e2e-init

ENV container=docker
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/e2e-init"]
