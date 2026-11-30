# Xiaomi-OCR-0 App（Go 实现 · 三平台）

`app/`（Python 版）的 **Go 重构**，覆盖 **Linux / macOS / Windows**：
API 与 Python 版逐字段兼容（路由一一对应），前端复用 `app/web/`（含样例区）。
内置模型走随包的 **llama.cpp**（sidecar llama-server，Ollama 兜底），
PDF 解析走随包 **PDFium**；三平台默认用**系统默认浏览器**打开界面，
macOS 可加 `--window` 改走 WKWebView 原生窗口（关窗即退出）。
构建全程离线（Go 依赖已 vendored），运行零远端调用（全部 127.0.0.1）。

官方项目：https://github.com/xiaomi-research/Xiaomi-OCR-0
（模型权重：HF `xiaomi-research/Xiaomi-OCR-0`，Ollama `longwayxu/xiaomi-ocr-0:bf16`）

## 快速开始

```bash
# 0) 前置：Go ≥ 1.26；Linux/macOS 另需 C 编译器（clang/gcc），Windows 不需要

# 1) 拉取随包二进制（llama.cpp + PDFium，约 180 MB；Windows 可用 Git Bash 执行）
core/scripts/fetch_third_party.sh

# 2) 放回模型（GGUF 不进 git，见「模型恢复」）

# 3) 跑起来
./run.sh          # 自动编译 + 启动 + 打开系统默认浏览器
.\run.ps1         # Windows
```

首次启动后台加载模型约 10–30 秒（llama-server 自动拉起，8190 端口）。

**整目录拷贝到另一台机器（免 git、免构建）**：实测把 `go/` 整拷（含
`macos/llama`、`model/*.gguf`）到新位置后 `./run.sh` 直接可跑——依赖链只有
系统框架；llama 动态库经 `@rpath`/`@loader_path` 随目录走；有现成二进制时
run.sh 不再要求 Go。边界：仅 **Apple Silicon**（app 与 llama 均为 arm64，
Intel Mac 需重编译换包）、**macOS ≥ 13**；经浏览器/网盘/AirDrop 传输带
Gatekeeper quarantine 被拦时：`xattr -dr com.apple.quarantine go/`。
Windows 同理拷 `windows/`（含 exe/llama/pdfium）后 `.\run.ps1` 直接跑，
仅需 VC++ 2015–22 运行库；Linux 无预编译产物，需在目标机跑
`run.sh`（首次要 Go+gcc）或从另一台 Linux 机连二进制一起拷。

## 平台支持总览

| 项目 | macOS | Linux x64 | Windows x64 |
| --- | --- | --- | --- |
| 界面 | 默认系统浏览器；`--window` 原生窗口；`--no-window` 纯服务 | 默认系统浏览器（`xdg-open`）；`--no-window` 纯服务 | 默认系统浏览器；`--no-window` 纯服务 |
| PDFium（随包 v160） | `libpdfium.dylib`（universal；macOS ≥13） | `libpdfium.so`（glibc ≥2.16） | `pdfium.dll`（静态 CRT，无额外运行时） |
| PDFium 绑定 | cgo + dlopen | cgo + dlopen | 纯 syscall（无 cgo，任意平台可交叉编译） |
| llama.cpp b12843（随包） | macos-arm64（Metal） | ubuntu-x64（CPU；系统库要求见下） | win-cpu-x64（CPU；需 VC++ 2015–22 x64 运行库） |
| 编译依赖 | Go + clang(cgo)，无需网络 | Go + gcc(cgo)，无需网络 | 只需 Go，无需网络 |
| 启动脚本 | `run.sh`（根目录与 `macos/` 各一份，内容相同） | `run.sh`（根目录与 `linux/` 各一份） | `run.ps1`（根目录与 `windows/` 各一份） |

## 目录结构

平台相关的运行文件（编译产物、llama/PDFium 库）放进同名平台目录；
源码与跨平台资源共用：

```
go/
  run.sh / run.ps1      # 启动脚本（自动定位根目录，放根或平台目录都能跑）
  macos/                # macOS 运行文件
    run.sh              #   启动脚本副本
    xiaomi-ocr-app-darwin-arm64   # 编译产物（gitignore）
    pdfium/libpdfium.dylib        # 随包 PDFium（进 git）
    llama/                        # 随包 llama-server + 动态库（gitignore，脚本拉取）
  linux/                # 同结构：run.sh、(编译产物)、pdfium/libpdfium.so、llama/
  windows/              # 同结构：run.ps1、xiaomi-ocr-app-*.exe、pdfium/pdfium.dll、llama/
  web/                  # 前端（与 app/web/ 逐字节一致，KaTeX 随包，零外链）
  model/                # GGUF 不进 git（见「模型恢复」；当前与 app/model/ 是两份独立文件，可按「模型恢复」一节改硬链接省 ~1.7G）
  core/
    cmd/xiaomi-ocr/     # 入口（darwin 窗口壳 window_darwin.go + 非 darwin stub）
    internal/           # server / pipeline / model / postprocess / pdfium / imaging
    third_party/pdfium/ # PDFium 及第三方库 LICENSE（仅分发合规用）
    vendor/             # Go 依赖 vendored（仅 golang.org/x/image），构建全程离线
    scripts/fetch_third_party.sh   # 拉取/刷新随包二进制（固定版本，幂等）
  out/                  # 运行产物：书籍转换结果、PDF 作业缓存、llama-server.log、app-<端口>.pid
```

## 构建 / 运行

```bash
# Linux / macOS（根目录或 macos/、linux/ 内的 run.sh 均可；源码更新会自动重编译）
./run.sh                       # 编译到对应平台目录 + 启动 + 开系统默认浏览器
./run.sh --window              # macOS：WKWebView 原生窗口（可选）
./run.sh --no-window           # 无桌面/服务器：只起服务
./run.sh --stop                # 优雅停止（SIGTERM，8s 超时补 SIGKILL）
PORT=8791 ./run.sh             # 换端口（或直接 --port 8791）
./macos/xiaomi-ocr-app-darwin-arm64 --port 8791 --no-window   # 直接跑已编译二进制
```

```powershell
# Windows（PowerShell x64；根目录或 windows\ 内的 run.ps1 均可）
.\run.ps1                      # 编译（CGO_ENABLED=0）+ 启动 + 开浏览器
.\run.ps1 -NoWindow -Port 8791
```

任意平台交叉编译 Windows 版（Windows 侧无 cgo 代码）：

```bash
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath \
  -o windows/xiaomi-ocr-app-windows-amd64.exe ./core/cmd/xiaomi-ocr
```

Linux 版需在 Linux 本机编译（cgo 需本机 gcc，无法从 mac 交叉）。

常用旗标：`--port`（默认 8790）、`--host`（默认 127.0.0.1）、
`--no-window`（纯服务）、`--window`（macOS 原生窗口）、`--root`（手动指定运行根目录）。

停止机制：端口绑定成功后写 `out/app-<端口>.pid`（多实例互不覆盖，退出时自清）；
`run.sh --stop` 扫描 out/ 下全部实例的 PID 文件（可一次停多个），兜底按命令行
匹配平台目录二进制（Linux 再加 `/proc/<pid>/exe` 精确匹配）。
SIGTERM 走统一收尾（只停本 App 自己拉起的 llama-server——复用了外部
llama-server / Python 版的实例时，退出不会误杀对方）。Windows 用 Ctrl+C。

## 模型恢复（GGUF 不进 git）

GitHub 单文件 100 MB 限制，两份 GGUF（1.5 GB + 200 MB）被 `.gitignore`
排除（`model/*.gguf`）；克隆后 `model/` 为空，App 会提示缺模型。
按 `model/MANIFEST.json` 里的文件名放回即可（App 按文件名定位，文件名必须一致）：

**方式 A · Ollama（推荐，字节级同源，sha256 与 MANIFEST 一致）**

```bash
ollama pull longwayxu/xiaomi-ocr-0:bf16
B=~/.ollama/models/blobs
cp "$B/sha256-f4f2f14b6d330a8e8df509b2de98bb4e2704a0ba6bead22e4d4b9361dc33c76f" \
   model/xiaomi-ocr-0-bf16.gguf
cp "$B/sha256-aa8b9bed474e2f5c34356c15e25c35a82f0da55ba6e76d36f710d6acdb82e2a8" \
   model/xiaomi-ocr-0-bf16-mmproj.gguf
```

（Ollama blob 文件名即内容 sha256，拷出即随包原件。）

**方式 B · HuggingFace（社区 GGUF 镜像，功能等效、非字节级一致）**

官方仓库 `xiaomi-research/Xiaomi-OCR-0`（原 SeerRay-Lab，旧名自动跳转）只发布
safetensors、无 GGUF；可用社区 BF16 镜像（下载即改成本项目文件名，
其 sha256 与 MANIFEST 不同属正常）：

```bash
curl -L -o model/xiaomi-ocr-0-bf16.gguf \
  https://huggingface.co/prithivMLmods/Xiaomi-OCR-0-GGUF/resolve/main/Xiaomi-OCR-0.BF16.gguf
curl -L -o model/xiaomi-ocr-0-bf16-mmproj.gguf \
  https://huggingface.co/prithivMLmods/Xiaomi-OCR-0-GGUF/resolve/main/Xiaomi-OCR-0.mmproj-bf16.gguf
```

**核对**（大小与 sha256 全值见 `model/MANIFEST.json`；方式 A 应完全一致）：

```bash
shasum -a 256 model/*.gguf    # macOS（Linux 用 sha256sum）
```

同仓库想省 ~1.7G 可改硬链接（两份 GGUF 逐字节一致时）：先 `shasum -a 256 app/model/*.gguf model/*.gguf` 核对一致，再在仓库根执行 `rm go/model/*.gguf && ln app/model/*.gguf go/model/`。注意：合并成同一份物理数据后，删除任一侧文件会同时削掉另一侧。
反向导入 Ollama：`ollama create xiaomi-ocr-0:app -f model/Modelfile`（sha256 去重）。

## 随包二进制（llama.cpp / PDFium）

- 一键拉取：`core/scripts/fetch_third_party.sh`（固定 llama.cpp `b12843` +
  PDFium `chromium/8179`/v160，幂等可重跑；依赖 curl/tar/unzip）。
- 存放：`<macos|linux|windows>/llama/`（约 175 MB，**不进 git**，需脚本拉取）；
  `<macos|linux|windows>/pdfium/`（随仓库分发，进 git）。
- 运行时查找顺序：随包平台目录 → 旧版 `core/third_party/...`（兼容 .app 包与
  旧发行件）→ PATH `llama-server`；都没有则走 Ollama 兜底。
- Windows 随包为 CPU 版（最稳、无驱动依赖）；要 GPU（vulkan/cuda）自行替换该目录文件。
- llama-server 停止语义：Unix 发 SIGTERM；Windows 无 SIGTERM，退出时直接 Kill
  （无落盘状态）。Windows 不做 lsof 孤儿清理。

## 依赖自包含性（审计结论）

- **构建离线**：`go mod vendor` 进仓库，`GOPROXY=off` + 空缓存实测
  darwin/windows 构建通过；除 Go 工具链（Linux/macOS 另需 C 编译器）外无外部获取。
- **运行离线**：代码零远端调用（全部 127.0.0.1：服务 8790、llama 8190、Ollama 11434）；
  前端零外链（KaTeX 随包，API 全相对路径）；外部命令均可选、静默降级
  （浏览器打开器 open/xdg-open/rundll32、Ollama、lsof）。
- **随包二进制的系统级要求**（DT_NEEDED/导入表实测）：
  | 组件 | 要求 |
  | --- | --- |
  | libpdfium.so (Linux) | 仅 glibc ≥2.16 / libgcc_s（主流发行版自带） |
  | llama-server (Linux) | glibc ≥2.34、libstdc++6（GLIBCXX_3.4.30）、libgomp1、libssl3 → `apt install libgomp1 libssl3`（Ubuntu 22.04+ 自带） |
  | pdfium.dll (Windows) | 无额外运行时（静态 CRT，仅系统核心 DLL） |
  | llama-server (Windows) | VCRUNTIME140 / MSVCP140 → VC++ 2015–2022 x64 可再发行组件（libomp.dll 已随包） |
  | macOS 两者 | macOS ≥13（Metal/AppKit 等系统框架） |

## 测试与验证

```bash
cd core
go vet ./cmd/... ./internal/... && go test ./internal/...
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go vet ./cmd/... ./internal/...
```

实测状态（macOS arm64 开发机）：

- **macOS 端到端**：默认浏览器模式全流程（编译 → 启动 → 开浏览器 → llama 就绪
  `/health` 200 → `run.sh --stop` 优雅收尾无残留）；样例 OCR、KIE、VQA、PDF 全流程；
  `internal/pdfium` 有随包库 dlopen 回归测试（`TestLoadBundledLibrary`）。
- **API 对齐**：与 `app/`（Python 版）路由 13/13 一一对应；`web/` 与 `app/web/` 逐字节一致。
- **模型完整性**：两份 GGUF sha256 实测与 `model/MANIFEST.json` 一致。
- **Windows amd64**：交叉编译 + vet 通过，产物在 `windows/`；**运行时未实测**
  （开发机为 macOS），pdfium/llama 绑定按官方 API 编写。
- **Linux x64**：曾对照 Python 版全流程验证；三平台目录改动后需在 Linux 机上
  `./run.sh` 重编译并复跑一次。

### 输出一致性说明

同一真实 PDF 与 Python 版内容一致（相似度 99.89%，仅块间空行差异）。差异来源是输入
像素级不同——pypdfium2 自带 pdfium 与 bblanchon pdfium(160) 页面宽度差 1px、
PIL BICUBIC 与 xdraw.CatmullRom 重采样实现不同——模型在 temperature 0 下对像素敏感。
同机重复推理结果完全确定；跨引擎像素等价不被承诺（Python 版 ollama_backend 同款声明）。

## 附注

- 目录历史：原名 `linux-go`（只面向 Linux）→ 覆盖三平台后更名 `go/`；
  实现由 `new-go2/`（Go macOS 版）移植，早期布局 `core/bin/`、`core/third_party/llama/`
  已迁移至平台目录（代码保留旧路径兜底，兼容 .app 打包与旧发行件）。
- `model/MANIFEST.json` 记录模型元数据与校验值；`model/Modelfile` 供 Ollama 导入。
