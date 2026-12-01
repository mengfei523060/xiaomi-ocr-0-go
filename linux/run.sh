#!/usr/bin/env bash
# Linux 直跑启动器（本目录即分发目录：libpdfium.so 在此，二进制编译后也放这里）。
# 源码有变化时自动编译进本目录；ROOT 取上级（需旁边有 web/、out/；编译还需 core/）。
# 复制「linux/ + web/ + out/」到新机器后，本脚本直接用现成二进制，无需 Go。
#   ./run.sh                 编译（如需要）并启动（自动用系统默认浏览器打开）
#   ./run.sh --no-browser    只起服务（无桌面/服务器场景）
#   ./run.sh --stop          停止正在运行的本 App（优雅：SIGTERM，8s 超时补 SIGKILL）
#   PORT=8791 ./run.sh       换端口
set -euo pipefail
SELF_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(dirname "$SELF_DIR")"
[ "$(uname -s)" = Linux ] || { echo "[run] 这是 Linux 启动器；macOS 请用 macos/run.sh"; exit 1; }
if command -v go >/dev/null 2>&1; then GOARCHN="$(go env GOARCH)"; else
  case "$(uname -m)" in arm64|aarch64) GOARCHN=arm64;; x86_64) GOARCHN=amd64;; *) GOARCHN=unknown;; esac
fi
BIN="$SELF_DIR/xiaomi-ocr-app-linux-$GOARCHN"

# ── --stop：扫描 out/ 下全部实例的 PID 文件（App 按端口各写一份，可停多实例），
# 兜底按命令行匹配；不依赖 ps：一律以 /proc/<pid>/exe 真实路径判定，
# 绝不用 pgrep -f 的命令行匹配下结论（grep 参数、含关键字的路径都会误判成 App）。
exe_is_app() {
  local exe
  exe="$(readlink -f "/proc/$1/exe" 2>/dev/null || true)"
  exe="${exe% (deleted)}"   # 运行中被重新编译过，exe 带 (deleted) 后缀
  case "${exe##*/}" in xiaomi-ocr-app-*) return 0 ;; *) return 1 ;; esac
}
stop_pids() {
  echo "[run] 停止 App（PID $*，SIGTERM）…"
  for pid in "$@"; do kill -TERM "$pid" 2>/dev/null || true; done
  for pid in "$@"; do
    for _ in $(seq 1 16); do
      kill -0 "$pid" 2>/dev/null || break
      sleep 0.5
    done
    if kill -0 "$pid" 2>/dev/null; then
      echo "[run] PID ${pid} 未在 8s 内退出，补发 SIGKILL"
      kill -KILL "$pid" 2>/dev/null || true
    fi
  done
  echo "[run] 已停止"
}
if [ "${1:-}" = "--stop" ]; then
  stopped=""
  # 主路径：ROOT/out 下的 pid 文件（app-<port>.pid；兼容旧版 app.pid）。
  for pidfile in "$ROOT"/out/app-*.pid "$ROOT"/out/app.pid; do
    [ -f "$pidfile" ] || continue
    pid="$(cat "$pidfile" 2>/dev/null || true)"
    case "$pid" in ''|*[!0-9]*) rm -f "$pidfile"; continue;; esac
    if kill -0 "$pid" 2>/dev/null && exe_is_app "$pid"; then
      stopped="${stopped:+$stopped }$pid"
    else
      rm -f "$pidfile" # 陈旧或已不是本 App 的 pid 文件
    fi
  done
  if [ -z "$stopped" ]; then
    # 兜底 1：命令行含本 App 二进制名（绝对/相对路径启动都能命中），exe 复核后才停。
    for pattern in "$BIN" "xiaomi-ocr-app-"; do
      for pid in $(pgrep -f "$pattern" 2>/dev/null || true); do
        exe_is_app "$pid" || continue
        stopped="${stopped:+$stopped }$pid"
      done
      [ -n "$stopped" ] && break
    done
  fi
  if [ -z "$stopped" ]; then
    # 兜底 2：按进程可执行文件真实路径（覆盖改名/移位的实例）
    for pid in $(pgrep -f 'xiaomi-ocr-app' 2>/dev/null || true); do
      exe="$(readlink -f "/proc/$pid/exe" 2>/dev/null || true)"
      exe="${exe% (deleted)}"   # 运行中被重新编译过，exe 带 (deleted) 后缀
      case "$exe" in "$ROOT"/*/xiaomi-ocr-app-*) stopped="${stopped:+$stopped }$pid"; break;; esac
    done
  fi
  if [ -z "$stopped" ]; then
    echo "[run] 没有在运行的 App 实例"
    exit 0
  fi
  # shellcheck disable=SC2086
  stop_pids $stopped
  exit 0
fi

# 已有二进制且源码不更新时不需要 Go（整拷分发目录可直接跑）；
# 缺二进制或源码更新时才要求 Go 工具链与 core/ 源码（Linux 编译需本机 gcc，cgo 不可交叉）。
NEED_BUILD=""
if [ ! -x "$BIN" ]; then
  NEED_BUILD=1
elif command -v go >/dev/null 2>&1 && [ -d "$ROOT/core" ] &&
     (cd "$ROOT/core" && [ -n "$(find cmd internal go.mod -newer "$BIN" 2>/dev/null)" ]); then
  NEED_BUILD=1
fi
# 已有二进制但本机根本执行不了（随拷贝带来的 glibc 偏旧 / 架构不符 / 另一系统的
# 错二进制）：126、127 是 shell 级 exec 失败，此时改为现场编译，
# 而不是把坏文件直接 exec 出一条看不懂的报错。
if [ -z "$NEED_BUILD" ] && [ -x "$BIN" ]; then
  rc=0; "$BIN" --help >/dev/null 2>&1 || rc=$?
  case $rc in
    126|127)
      echo "[run] 现有二进制在本机无法执行（glibc/架构不匹配，或拷来了其他系统的文件），改为现场编译"
      NEED_BUILD=1 ;;
  esac
fi
if [ -n "$NEED_BUILD" ]; then
  command -v go >/dev/null 2>&1 || { echo "[run] 需要 Go 工具链（apt install golang 或官方 tarball）"; exit 1; }
  [ -d "$ROOT/core" ] || { echo "[run] 需要现场编译，但旁边没有 core/ 源码——整拷时带上 core/，或换用与本机匹配的现成二进制"; exit 1; }
  # HOME 只读的环境（容器等）：模块/构建缓存放到工作区，避免 go 默认路径不可写。
  if touch "$HOME/.xoc_write_test" 2>/dev/null; then
    rm -f "$HOME/.xoc_write_test"
  else
    GOPATH="${GOPATH:-$ROOT/.gopath}"
    export GOPATH GOMODCACHE="${GOMODCACHE:-$GOPATH/pkg/mod}" GOCACHE="${GOCACHE:-$GOPATH/cache}"
    mkdir -p "$GOMODCACHE" "$GOCACHE"
  fi
  echo "[run] 编译…"
  (cd "$ROOT/core" && go build -trimpath -o "$BIN" ./cmd/xiaomi-ocr)
elif ! command -v go >/dev/null 2>&1; then
  echo "[run] 未装 Go：使用已拷贝的现成二进制"
fi

# PORT 环境变量与 --port 等效；显式 --port 优先（PORT=8791 ./run.sh --no-browser 也生效）。
has_port=0
for a in "$@"; do case "$a" in --port|--port=*) has_port=1;; esac; done
if [ "$has_port" = 0 ] && [ -n "${PORT:-}" ]; then
  set -- --port "$PORT" "$@"
fi
# BIN 是绝对路径启动；即便用户手动用相对路径起，--stop 的兜底 1 也能命中。
exec "$BIN" "$@"
