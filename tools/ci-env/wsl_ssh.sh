#!/bin/bash
# Prepares sshd on a new WSL 1 distribution. Runs as root.
set -euo pipefail
# WSL has no audit login uid to set.
sed -i 's/^session\s\+required\s\+pam_loginuid\.so/session optional pam_loginuid.so/' /etc/pam.d/sshd
# Each run makes host keys of its own.
rm -f /etc/ssh/ssh_host_*
apt-get clean
