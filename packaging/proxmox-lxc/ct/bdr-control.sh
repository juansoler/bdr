#!/usr/bin/env bash
source <(curl -fsSL https://raw.githubusercontent.com/community-scripts/ProxmoxVE/main/misc/build.func)
# Copyright (c) 2026 juansoler
# Author: juansoler
# License: Apache-2.0 | https://github.com/juansoler/bdr/blob/main/LICENSE
# Source: https://github.com/juansoler/bdr

APP="BDR"
var_tags="${var_tags:-backup;disaster-recovery}"
var_cpu="${var_cpu:-2}"
var_ram="${var_ram:-2048}"
var_disk="${var_disk:-16}"
var_os="${var_os:-debian}"
var_version="${var_version:-12}"
var_unprivileged="${var_unprivileged:-1}"

header_info "$APP"
variables
color
catch_errors

function update_script() {
  header_info
  check_container_storage
  check_container_resources
  if [[ ! -f /opt/bdr/bin/bdr-control ]]; then
    msg_error "No ${APP} Installation Found!"
    exit 1
  fi

  msg_info "Updating ${APP}"
  local tmp installer public_host
  tmp="$(mktemp -d)"
  trap 'rm -rf "$tmp"' RETURN
  installer="${tmp}/install-linux.sh"
  curl -fsSL "https://github.com/juansoler/bdr/releases/latest/download/install-linux.sh" -o "$installer"
  public_host="$(hostname -I | awk '{print $1}')"
  if [[ -n "$public_host" ]]; then
    $STD bash "$installer" --public-host "$public_host"
  else
    $STD bash "$installer"
  fi
  msg_ok "Updated ${APP} successfully!"
  exit 0
}

start
build_container
description

msg_ok "Completed successfully!\n"
echo -e "${CREATING}${GN}${APP} setup has been successfully initialized!${CL}"
echo -e "${INFO}${YW} Access the web panel using the following URL:${CL}"
echo -e "${TAB}${GATEWAY}${BGN}http://${IP}:8080${CL}"
echo -e "${INFO}${YW} Retrieve the initial admin token inside the container:${CL}"
echo -e "${TAB}${GATEWAY}${BGN}grep '^BDR_ADMIN_TOKEN=' /etc/bdr/bdr.env${CL}"
