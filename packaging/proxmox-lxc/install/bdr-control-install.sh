#!/usr/bin/env bash

# Copyright (c) 2026 juansoler
# Author: juansoler
# License: Apache-2.0 | https://github.com/juansoler/bdr/blob/main/LICENSE
# Source: https://github.com/juansoler/bdr

source /dev/stdin <<<"$FUNCTIONS_FILE_PATH"
color
verb_ip6
catch_errors
setting_up_container
network_check
update_os

msg_info "Installing Dependencies"
$STD apt-get install -y --no-install-recommends \
  curl \
  ca-certificates \
  openssl
msg_ok "Installed Dependencies"

msg_info "Installing BDR Self-Hosted (bdr-control)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
curl -fsSL "https://github.com/juansoler/bdr/releases/latest/download/install-linux.sh" -o "${tmp}/install-linux.sh"
chmod +x "${tmp}/install-linux.sh"

ct_ip="$(hostname -I | awk '{print $1}')"
if [[ -n "$ct_ip" ]]; then
  $STD bash "${tmp}/install-linux.sh" --public-host "$ct_ip"
else
  $STD bash "${tmp}/install-linux.sh"
fi
msg_ok "Installed BDR Self-Hosted (bdr-control)"

motd_ssh
customize
cleanup_lxc
