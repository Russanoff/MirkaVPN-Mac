#!/bin/bash
# Сборка МиркаВПН для macOS (можно на Linux): bash build.sh <папка с sing-box-darwin-amd64 и sing-box-darwin-arm64>
# Результат: dist/MirkaVPN.app и dist/MirkaVPN-mac-<версия>.zip
set -euo pipefail
cd "$(dirname "$0")"
SB="$(cd "$1" && pwd)"
V=$(sed -n 's/.*Version *= *"\([^"]*\)".*/\1/p' main.go)
A=dist/MirkaVPN.app/Contents
rm -rf dist && mkdir -p "$A/MacOS" "$A/Resources"
for a in amd64 arm64; do
  CGO_ENABLED=0 GOOS=darwin GOARCH=$a go build -trimpath -ldflags "-s -w" -o "$A/Resources/mirka-$a" .
  cp "$SB/sing-box-darwin-$a" "$A/Resources/sing-box-$a"
done
cp app/MirkaVPN "$A/MacOS/"
cp app/install.sh app/ru.mirkaprotected.vpn.plist app/AppIcon.icns "$A/Resources/"
sed "s/VERSION/$V/g" app/Info.plist > "$A/Info.plist"
python3 pack.py dist/MirkaVPN.app "dist/MirkaVPN-mac-$V.zip"
echo "Готово: dist/MirkaVPN-mac-$V.zip"
