#!/usr/bin/env bash
# install.sh — build attend, install attendd as a LaunchAgent, install the
# hosts-edit sudoers rule, and load it.
#
# Run from the libraries/attend/ directory:
#   ./install/install.sh
#
# This is intentionally a single shell script (not a Makefile target) so the
# install steps are explicit and reviewable.

set -euo pipefail

DIR="$(cd "$(dirname "$0")/.." && pwd)"
BIN_DIR="${HOME}/.local/bin"
CONF_DIR="${HOME}/.config/attend"
PLIST_DIR="${HOME}/Library/LaunchAgents"
PLIST_PATH="${PLIST_DIR}/com.attend.attendd.plist"
WATCH_PLIST_PATH="${PLIST_DIR}/com.attend.attendwatch.plist"
MENU_PLIST_PATH="${PLIST_DIR}/com.attend.attendmenu.plist"

mkdir -p "${BIN_DIR}" "${CONF_DIR}" "${PLIST_DIR}"

echo "[attend] building binaries -> ${BIN_DIR}"
( cd "${DIR}" && go build -o "${BIN_DIR}/attendd" ./cmd/attendd )
( cd "${DIR}" && go build -o "${BIN_DIR}/attend" ./cmd/attend )
( cd "${DIR}/swift/AttendFriction" && ./build.sh )
( cd "${DIR}/swift/AttendWatch" && ./build.sh )
( cd "${DIR}/swift/AttendMenu" && ./build.sh )
install -m 0755 "${DIR}/swift/AttendFriction/AttendFriction" "${BIN_DIR}/AttendFriction"
install -m 0755 "${DIR}/swift/AttendWatch/AttendWatch" "${BIN_DIR}/AttendWatch"
install -m 0755 "${DIR}/swift/AttendMenu/AttendMenu" "${BIN_DIR}/AttendMenu"

echo "[attend] writing ${PLIST_PATH}"
sed \
    -e "s#{{ATTENDD_BIN}}#${BIN_DIR}/attendd#g" \
    -e "s#{{FRICTION_APP_BIN}}#${BIN_DIR}/AttendFriction#g" \
    -e "s#{{HOME}}#${HOME}#g" \
    "${DIR}/install/com.attend.attendd.plist.tmpl" > "${PLIST_PATH}"

echo "[attend] writing ${WATCH_PLIST_PATH}"
sed \
    -e "s#{{ATTENDWATCH_BIN}}#${BIN_DIR}/AttendWatch#g" \
    -e "s#{{LOG_DIR}}#${CONF_DIR}#g" \
    "${DIR}/install/com.attend.attendwatch.plist.tmpl" > "${WATCH_PLIST_PATH}"

echo "[attend] writing ${MENU_PLIST_PATH}"
sed \
    -e "s#{{ATTENDMENU_BIN}}#${BIN_DIR}/AttendMenu#g" \
    -e "s#{{LOG_DIR}}#${CONF_DIR}#g" \
    "${DIR}/install/com.attend.attendmenu.plist.tmpl" > "${MENU_PLIST_PATH}"

echo "[attend] (re)loading LaunchAgent"
launchctl unload "${PLIST_PATH}" 2>/dev/null || true
launchctl load "${PLIST_PATH}"
launchctl unload "${WATCH_PLIST_PATH}" 2>/dev/null || true
launchctl load "${WATCH_PLIST_PATH}"
launchctl unload "${MENU_PLIST_PATH}" 2>/dev/null || true
launchctl load "${MENU_PLIST_PATH}"

cat <<EOF

attend is installed. Quick sanity check:

  attend status

To uninstall:
  launchctl unload ${PLIST_PATH}
  launchctl unload ${WATCH_PLIST_PATH}
  launchctl unload ${MENU_PLIST_PATH}
  rm ${PLIST_PATH} ${WATCH_PLIST_PATH} ${MENU_PLIST_PATH}
  rm ${BIN_DIR}/attend ${BIN_DIR}/attendd ${BIN_DIR}/AttendFriction ${BIN_DIR}/AttendWatch ${BIN_DIR}/AttendMenu

NOTE: editing /etc/hosts requires root. The simplest options:
  - Run attendd as root (LaunchDaemon, not LaunchAgent). To do that, copy
    the plist to /Library/LaunchDaemons/ and reload.
  - Or, allow attendd to write hosts via a sudoers rule for a privileged
    helper. See README for the helper-binary pattern.

By default this script installs as a LaunchAgent (user-level), which means
domain blocking via /etc/hosts will be a no-op until you elevate. App
blocking, friction (browser extension), and the rule API all work fine
without root.
EOF
