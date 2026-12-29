#!/usr/bin/env bash
# 本地构建 Windows x64 安装包与更新资产（不发布）。
# 签名私钥从 MYGO_UPDATER_PRIVATE_KEY 读取；未设置时尝试
# ~/.config/mygo/update-keys/mygo-update.key。
set -euo pipefail
cd "$(dirname "$0")/.."

if [[ -z "${MYGO_UPDATER_PRIVATE_KEY:-}" ]]; then
  key="${HOME}/.config/mygo/update-keys/mygo-update.key"
  if [[ -f "$key" ]]; then
    MYGO_UPDATER_PRIVATE_KEY="$(cat "$key")"
    export MYGO_UPDATER_PRIVATE_KEY
  fi
fi

go test ./...
go tool mygo build -platform windows/amd64 "$@"
