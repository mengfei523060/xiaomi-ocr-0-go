#!/usr/bin/env bash
# 拉取三平台随包二进制（固定版本，幂等可重跑）：
#   PDFium  chromium/8179 (v160)  → <macos|linux|windows>/ 平台分发目录
#   （LICENSE + licenses/ + VERSION 同步进三个平台目录，随二进制分发）
# 依赖：curl、tar。
# 2026-12-01 起不再拉取 llama.cpp：三平台内置模型统一走 Ollama
# （model/Modelfile + ollama create，或 ollama pull longwayxu/xiaomi-ocr-0）。
set -euo pipefail
cd "$(dirname "$0")/../.."   # go/ 根目录（脚本位于 core/scripts/）
PDFIUM_TAG="chromium%2F8179"   # 即 v160/8179，与已验证输出一致
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

fetch() { curl -fsSL --retry 3 -o "$TMP/$1" "$2"; }

# ── PDFium：mac arm64 dylib + win-x64 dll（linux .so 已随仓库分发） ──
fetch pdfium-mac-arm64.tgz "https://github.com/bblanchon/pdfium-binaries/releases/download/$PDFIUM_TAG/pdfium-mac-arm64.tgz"
fetch pdfium-win-x64.tgz  "https://github.com/bblanchon/pdfium-binaries/releases/download/$PDFIUM_TAG/pdfium-win-x64.tgz"
mkdir -p "$TMP/pmac" && tar xzf "$TMP/pdfium-mac-arm64.tgz" -C "$TMP/pmac"
mkdir -p "$TMP/pwin" && tar xzf "$TMP/pdfium-win-x64.tgz" -C "$TMP/pwin"
find "$TMP/pmac" -name libpdfium.dylib -exec cp {} "macos/libpdfium.dylib" \;
find "$TMP/pwin" -name pdfium.dll      -exec cp {} "windows/pdfium.dll" \;

# 许可证与版本标记随各平台二进制分发（BSD/MIT 法定义务）：
# mac/win 从刚解包的 tarball 取，linux 目录沿用仓库分发版本。
for d in macos windows; do
  lic="$(find "$TMP/pmac" -name LICENSE -print -quit)"
  [ -n "$lic" ] && cp "$lic" "$d/LICENSE.pdfium"
  licdir="$(find "$TMP/pmac" -type d -name licenses -print -quit)"
  [ -n "$licdir" ] && { rm -rf "$d/licenses"; cp -R "$licdir" "$d/licenses"; }
done
for d in macos linux windows; do
  echo "chromium/8179 (v160)" > "$d/PDFIUM_VERSION"
done

echo "[fetch] 完成："
ls macos linux windows
