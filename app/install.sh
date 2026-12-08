#!/bin/sh
# Ставит (или обновляет) службу МиркаВПН. Запускается приложением с правами администратора: install.sh <папка Resources>
set -e
D="/Library/Application Support/MirkaVPN"
P="/Library/LaunchDaemons/ru.mirkaprotected.vpn.plist"
R="$1"
A=amd64
[ "$(sysctl -n hw.optional.arm64 2>/dev/null)" = "1" ] && A=arm64
launchctl bootout system/ru.mirkaprotected.vpn 2>/dev/null || true
mkdir -p "$D"
chmod 755 "$D"
cp -f "$R/mirka-$A" "$D/mirka"
cp -f "$R/sing-box-$A" "$D/sing-box"
cp -f "$R/ru.mirkaprotected.vpn.plist" "$P"
chown root:wheel "$D/mirka" "$D/sing-box" "$P"
chmod 755 "$D/mirka" "$D/sing-box"
chmod 644 "$P"
xattr -c "$D/mirka" "$D/sing-box" 2>/dev/null || true
for i in 1 2 3 4 5 6 7 8 9 10; do
  launchctl bootstrap system "$P" 2>/dev/null && exit 0
  sleep 1
done
launchctl bootstrap system "$P"
