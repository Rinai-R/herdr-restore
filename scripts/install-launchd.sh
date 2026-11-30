#!/bin/sh
# Install/refresh the herdr-restore LaunchAgent.
#   HERDR_RESTORE_LABEL     launchd label (default local.herdr-restore)
#   HERDR_RESTORE_KEEP_ENV  --keep-env (default PATH)
#   HERDR_RESTORE_NOTIFY    --notify shell command, given what was restored on stdin (default none)
set -eu
ROOT=$(cd "$(dirname "$0")/.." && pwd)
LABEL=${HERDR_RESTORE_LABEL:-local.herdr-restore}
PLIST="$HOME/Library/LaunchAgents/$LABEL.plist"
BIN="$ROOT/bin/herdr-restore"
[ -x "$BIN" ] || { echo "missing $BIN: run 'make build' first" >&2; exit 1; }
LOGDIR="$HOME/.local/state/herdr-restore"
mkdir -p "$LOGDIR" "$HOME/Library/LaunchAgents"

xml() { printf '%s' "$1" | sed 's/&/\&amp;/g; s/</\&lt;/g'; }
NOTIFY=""
if [ -n "${HERDR_RESTORE_NOTIFY:-}" ]; then
  NOTIFY="<string>--notify</string><string>$(xml "$HERDR_RESTORE_NOTIFY")</string>"
fi

cat >"$PLIST" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>$LABEL</string>
  <key>ProgramArguments</key>
  <array>
    <string>$BIN</string>
    <string>--keep-env</string><string>$(xml "${HERDR_RESTORE_KEEP_ENV:-PATH}")</string>
    $NOTIFY
  </array>
  <key>EnvironmentVariables</key>
  <dict>
    <key>PATH</key><string>$(xml "$PATH")</string>
    <key>HOME</key><string>$HOME</string>
    <key>LANG</key><string>en_US.UTF-8</string>
  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>ThrottleInterval</key><integer>30</integer>
  <key>StandardOutPath</key><string>$(xml "$LOGDIR/daemon.log")</string>
  <key>StandardErrorPath</key><string>$(xml "$LOGDIR/daemon.log")</string>
</dict>
</plist>
PLIST

launchctl bootout "gui/$(id -u)/$LABEL" 2>/dev/null || true
launchctl bootstrap "gui/$(id -u)" "$PLIST"
echo "installed $PLIST"
launchctl print "gui/$(id -u)/$LABEL" | grep -E '^\s*(state|pid) ='
