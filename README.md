# Xiaomi-OCR-0 App（Go 实现 · 三平台）

`python/`（Python 版）的 **Go 重构**，覆盖 **Linux / macOS / Windows**：
API 与 Python 版逐字段兼容（路由一一对应，双端共同移除的少数路由见文末「API 对齐」），
前端与 `python/web/` 同一套。
内置模型三平台统一走 **Ollama**，模型为用户前置安装（`ollama pull longwayxu/xiaomi-ocr-0`；
2026-12-01 起移除 llama.cpp sidecar，随包 GGUF 亦取消，见「模型安装与识别」），
PDF 解析走随包 **PDFium**；无原生窗口，三平台统一在启动后用
**系统默认浏览器**打开界面（`--no-browser` 只起服务）。
Go 代码只用标准库（无第三方依赖），构建全程离线，运行零远端调用（全部 127.0.0.1）。

官方项目：https://github.com/xiaomi-research/Xiaomi-OCR-0
（模型权重：HF `xiaomi-research/Xiaomi-OCR-0`，Ollama 库 `longwayxu/xiaomi-ocr-0`）

## 快速开始

```bash
# 0) 前置：Go ≥ 1.26；Linux/macOS 另需 C 编译器（clang/gcc），Windows 不需要

# 1) 前置（一次性）：安装并启动 Ollama（https://ollama.com），再拉模型（约 1.8 GB）：
ollama pull longwayxu/xiaomi-ocr-0

# 2) （可选）刷新随包 PDFium（已随仓库分发在 macos/ linux/ windows/ 平台目录；Windows 可用 Git Bash 执行）
core/scripts/fetch_third_party.sh

# 3) 跑起来（启动脚本在每个平台目录里各一份）
./macos/run.sh      # macOS；自动编译 + 启动 + 打开系统默认浏览器
./linux/run.sh      # Linux
windows\run.ps1     # Windows（PowerShell）
```

模型运行时是 Ollama：App 只对接已拉取好的 xiaomi-ocr-0（识别规则见「模型安装与识别」），
不导入、不下载；推理由 Ollama 按需加载/卸载，App 不管理 Ollama 进程。

**换机运行（免 git、免构建）**：只拷「平台目录 + `web/` + `out/`」到新位置
（平台目录约 20 MB：可执行 + 启动脚本 + 随包 PDFium），或直接运行平台目录里的可执行
文件，或跑同目录的 `run.sh` / `run.ps1`——可执行向上找 `web/` 与 `out/`，PDFium 从
同目录加载；有现成二进制时脚本不再要求 Go。边界：仅 **Apple Silicon**（app 二进制与随包
dylib 均为 arm64）、**macOS ≥ 13**；经浏览器/网盘/AirDrop 传输带
Gatekeeper quarantine 被拦时：`xattr -dr com.apple.quarantine go/`。
Windows 同理整拷后 `windows\run.ps1` 直接跑（exe 与 pdfium.dll 均在 `windows/` 内），
无需任何额外运行库（pdfium.dll 静态 CRT）；Linux 未随包二进制
（历史产物属旧架构，已删；目标机跑 `linux/run.sh` 编译，需 Go+gcc）。
**Linux 换机实测**：首次 `linux/run.sh` 会在平台目录产出本机二进制——带着它整拷到其他
x86_64 Linux（**glibc ≥ 2.34**，即 Ubuntu 22.04 / Debian 12 / Fedora 35+）可直接跑、无需 Go；
glibc 更旧、架构不同或拷来的是其他系统的错二进制时，`run.sh` 探测到执行失败会自动
现场重编译（此时需目标机有 Go+gcc；只拷分发三件套则给明确报错）。
目标机需自行安装并启动 Ollama，并 `ollama pull longwayxu/xiaomi-ocr-0`。

## 平台支持总览

| 项目 | macOS | Linux x64 | Windows x64 |
| --- | --- | --- | --- |
| 界面 | 默认系统浏览器；`--no-browser` 纯服务 | 默认系统浏览器（`xdg-open`）；`--no-browser` 纯服务 | 默认系统浏览器；`--no-browser` 纯服务 |
| PDFium（随包 v160） | `libpdfium.dylib`（arm64 单片；macOS ≥13） | `libpdfium.so`（glibc ≥2.16） | `pdfium.dll`（静态 CRT，无额外运行时） |
| PDFium 绑定 | cgo + dlopen | cgo + dlopen | 纯 syscall（无 cgo，任意平台可交叉编译） |
| 模型运行时（前置安装，非随包）：Ollama + `ollama pull xiaomi-ocr-0` | Metal（官方 pkg） | CPU/CUDA（官方 install.sh） | CPU/CUDA（官方 exe） |
| 编译依赖 | Go + clang(cgo)，无需网络 | Go + gcc(cgo)，无需网络 | 只需 Go，无需网络 |
| 启动脚本 | `macos/run.sh` | `linux/run.sh` | `windows\run.ps1`（平台目录各一份） |

## 目录结构

代码与资源共用一套；**可执行文件与随包 PDFium 库按平台放在根目录的
`macos/`、`linux/`、`windows/` 分发目录**——换机运行只需复制
「对应平台目录 + `web/` + `out/`」三项（2026-12-01 布局调整）：

```
go/
  web/                  # 前端（与 python/web/ 同一套；KaTeX 随包，零外链）
  macos/                # run.sh + xiaomi-ocr-app-darwin-arm64 + libpdfium.dylib(arm64)
  linux/                # run.sh + libpdfium.so（二进制在 Linux 机上由 run.sh 编译产出）
  windows/              # run.ps1 + xiaomi-ocr-app-windows-amd64.exe + pdfium.dll（静态 CRT）
    # 三个平台目录各含 LICENSE.pdfium + licenses/ + PDFIUM_VERSION（随二进制分发）
  core/                 # 全部源码（编译时才用到）：
    cmd/xiaomi-ocr/     #   入口（纯 Go，无原生窗口壳）
    internal/           #   server / pipeline / model / postprocess / pdfium / imaging
    scripts/fetch_third_party.sh   # 拉取/刷新随包 PDFium（固定版本，幂等）
  out/                  # 运行产物：书籍转换结果、PDF 作业缓存、app-<端口>.pid
```

## 构建 / 运行

```bash
# Linux / macOS（平台目录里的 run.sh；源码更新会自动重编译，产物放回本平台目录）
./macos/run.sh                   # 编译 + 启动 + 开系统默认浏览器（linux/ 同理）
./macos/run.sh --no-browser      # 无桌面/服务器：只起服务
./macos/run.sh --stop            # 优雅停止（SIGTERM，8s 超时补 SIGKILL）
PORT=8791 ./macos/run.sh         # 换端口（或直接 --port 8791）
./macos/xiaomi-ocr-app-darwin-arm64 --port 8791 --no-browser   # 直接跑已编译二进制
```

```powershell
# Windows（PowerShell x64；windows\run.ps1）
.\windows\run.ps1                # 编译（CGO_ENABLED=0）+ 启动 + 开浏览器
.\windows\run.ps1 -NoBrowser -Port 8791
```

任意平台交叉编译 Windows 版（Windows 侧无 cgo 代码；go.mod 在 `core/`，需进入）：

```bash
cd core
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath \
  -o ../windows/xiaomi-ocr-app-windows-amd64.exe ./cmd/xiaomi-ocr
```

Linux 版需在 Linux 本机编译（cgo 需本机 gcc，无法从 mac 交叉）。

常用旗标：`--port`（默认 8790）、`--host`（默认 127.0.0.1）、
`--no-browser`（纯服务）、`--root`（手动指定运行根目录）。

停止机制：端口绑定成功后写 `out/app-<端口>.pid`（多实例互不覆盖，退出时自清）；
平台目录的 `run.sh --stop` 扫描上级 `out/` 下全部实例的 PID 文件（可一次停多个），兜底按命令行
匹配各平台目录下的 `xiaomi-ocr-app-*` 二进制（Linux 再加 `/proc/<pid>/exe` 精确匹配）。
SIGTERM 走统一收尾；Ollama 是共享的系统服务，不随本 App 启停。Windows 用 Ctrl+C。

## 模型安装与识别（不随包）

模型是用户侧前置要求（三平台一致）：

```bash
ollama pull longwayxu/xiaomi-ocr-0        # 官方 Ollama 库，约 1.8 GB
```

App 的识别优先级（多个已装时取先者）：`longwayxu/xiaomi-ocr-0:latest` →
`longwayxu/xiaomi-ocr-0:bf16` → `xiaomi-ocr-0:latest` → 历史本地导入标签
`xiaomi-ocr-0:app`（老用户沿用无缝）→ 任何名字含 `xiaomi-ocr-0` 的其他标签
（自制量化/自定义 tag 也接受）。缺失时启动日志与页面顶栏给出 pull 命令；
App 自身不下载、不导入，保持运行离线。

## 模型运行时（Ollama）

- 三平台统一走 Ollama（默认 `http://127.0.0.1:11434`，可用 `APP_OLLAMA_URL` 覆盖）。
- 模型为用户前置安装（见「模型安装与识别」）；随包 GGUF、`ollama create` 导入通道
  与 `POST /api/model/import` 已一并移除。
- API：`POST /api/model/serve` 幂等对接已装模型（缺失返回含 pull 命令的错误）；
  `GET /api/model` 返回探测总览（installed / runtimes.ollama / preferred / hint）。
- Ollama 是共享系统服务：App 从不拉起、也从不杀掉它，退出无端口清扫。
- pipeline 层保留 OpenAI 兼容通道（`backend=openai`，任意 `/v1` 端点）供外部接入；
  UI 恒定使用内置 Ollama 配置。

## 随包二进制（PDFium）

- 一键刷新：`core/scripts/fetch_third_party.sh`（固定 PDFium `chromium/8179`/v160，
  幂等可重跑；依赖 curl/tar）。
- 存放：`macos/libpdfium.dylib`、`linux/libpdfium.so`、`windows/pdfium.dll`，
  各平台目录同时带 `LICENSE.pdfium` + `licenses/` + `PDFIUM_VERSION`（随二进制分发，进 git）。
  运行时加载顺序：可执行文件同目录 → 根目录同名平台目录。

## 依赖自包含性（审计结论）

- **构建离线**：`core/` 只用 Go 标准库（`go.mod` 无第三方依赖），`GOPROXY=off` +
  空缓存实测 darwin/windows 构建通过；除 Go 工具链（Linux/macOS 另需 C 编译器）外无外部获取。
- **运行离线**：代码零远端调用（全部 127.0.0.1：服务 8790、Ollama 11434）；
  前端零外链（KaTeX 随包，API 全相对路径）；浏览器打开器（open/xdg-open/rundll32）
  可选、静默降级；Ollama 为内置模型的必需运行时，缺失时给出明确中文提示。
- **随包二进制的系统级要求**（DT_NEEDED/导入表实测）：
  | 组件 | 要求 |
  | --- | --- |
  | libpdfium.so (Linux) | 仅 glibc ≥2.16 / libgcc_s（主流发行版自带） |
  | pdfium.dll (Windows) | 无额外运行时（静态 CRT，仅系统核心 DLL） |
  | libpdfium.dylib (macOS) | macOS ≥13 |
  | Ollama（非随包） | 按 ollama.com 官方要求（Metal / CUDA / CPU 后端由 Ollama 自行选择） |

## 测试与验证

```bash
cd core
go vet ./cmd/... ./internal/... && go test ./internal/...
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./cmd/... ./internal/...
```

实测状态（macOS arm64 开发机）：

- **macOS 端到端**：默认浏览器模式全流程（编译 → 启动 → 开浏览器 → Ollama 模型就绪 →
  `run.sh --stop` 优雅收尾无残留）；OCR、KIE、VQA、PDF 全流程；
  `internal/pdfium` 有随包库 dlopen 回归测试（`TestLoadBundledLibrary`）。
- **API 对齐**：与 `python/`（Python 版）路由一一对应（样例两条路由 `/api/samples`、
  `/api/sample/*` 已随样例区移除；`/api/check`、`/api/model/stop` 已随精简双端一并删除）；
  `web/` 源自 `python/web/`（已去样例区、文案改为 Ollama）。
- **模型对接**：Ollama 已装模型即自动识别（候选优先级见「模型安装与识别」）；
  未装/未启动/未拉取三种缺失状态均给出明确中文指引。
- **Windows amd64**：交叉编译 + vet 通过，产物在 `windows/`；**运行时未实测**
  （开发机为 macOS），pdfium 绑定按官方 API 编写。
- **Linux x64**：曾对照 Python 版全流程验证；目录改动后需在 Linux 机上
  `linux/run.sh` 重编译并复跑一次。

### 输出一致性说明

同一真实 PDF 与 Python 版内容一致（相似度 99.89%，仅块间空行差异）。差异来源是输入
像素级不同——pypdfium2 自带 pdfium 与 bblanchon pdfium(160) 页面宽度差 1px、
PIL BICUBIC 与 Go 侧手写 Catmull-Rom 重采样实现不同——模型在 temperature 0 下对像素敏感。
同机重复推理结果完全确定；跨引擎像素等价不被承诺（Python 版 ollama_backend 同款声明）。

## 附注

- 目录历史：原名 `linux-go`（只面向 Linux）→ 覆盖三平台后更名 `go/`；
  实现由 `new-go2/`（Go macOS 版）移植；2026-12-01 起 llama.cpp sidecar 全面移除，
  三平台统一 Ollama；同日布局调整：可执行与随包 PDFium 从 `core/bin/`、
  `core/third_party/` 迁入根目录 `macos/`、`linux/`、`windows/` 分发目录（启动脚本也
  移入各平台目录，根目录不再放），复制「平台目录 + `web/` + `out/`」即可换机运行。
- 2026-12-01：`model/`（两份 GGUF + MANIFEST + Modelfile）移除，模型统一由用户
  `ollama pull longwayxu/xiaomi-ocr-0`；历史导入标签 `xiaomi-ocr-0:app` 仍被识别。
