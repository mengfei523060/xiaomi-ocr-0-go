# run.ps1 —— Windows 直跑启动器（本目录即分发目录：exe 与 pdfium.dll 同级）。
# 源码有变化时自动编译进本目录；ROOT 取上级（需旁边有 web\、out\；编译还需 core\）。
# 复制「windows\ + web\ + out\」到新机器后，本脚本直接用现成 exe，无需 Go。
#   .\run.ps1                    编译（如需要）并启动（自动开浏览器）
#   .\run.ps1 -NoBrowser         只起服务
#   .\run.ps1 -Port 8791         换端口
# Windows 侧无 cgo（PDFium 走纯 syscall 绑定），只需要 Go，不需要 C 工具链。
param(
  [switch][Alias('NoWindow')]$NoBrowser,
  [int]$Port = 8790
)
$ErrorActionPreference = "Stop"
$SelfDir = $PSScriptRoot
$Root = Split-Path -Parent $SelfDir
$arch = if (Get-Command go -ErrorAction SilentlyContinue) { (& go env GOARCH).Trim() } else {
  if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") { "arm64" } else { "amd64" }
}
$Bin = Join-Path $SelfDir "xiaomi-ocr-app-windows-$arch.exe"

# 任一源文件比二进制新（或没有二进制）就重新编译——与 run.sh 的 find -newer 同语义，
# 改完源码直接 .\run.ps1 即可生效，不会悄悄跑旧 exe。
$needBuild = -not (Test-Path $Bin)
$core = Join-Path $Root "core"
if (-not $needBuild -and (Get-Command go -ErrorAction SilentlyContinue) -and (Test-Path $core)) {
  Set-Location $core
  $newest = Get-ChildItem -Recurse -File -Path cmd, internal, go.mod |
    Sort-Object LastWriteTimeUtc -Descending | Select-Object -First 1
  if ($newest -and $newest.LastWriteTimeUtc -gt (Get-Item $Bin).LastWriteTimeUtc) { $needBuild = $true }
}
if ($needBuild) {
  if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    Write-Host "[run] 需要 Go 工具链（winget install GoLang.Go 或官方 msi）"; exit 1
  }
  if (-not (Test-Path $core)) { Write-Host "[run] 缺可执行文件，且旁边没有 core\ 源码可编译"; exit 1 }
  Write-Host "[run] 编译…"
  Set-Location $core
  $env:CGO_ENABLED = "0"
  go build -trimpath -o $Bin .\cmd\xiaomi-ocr
  if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
}

$runArgs = @("--port", "$Port")
if ($NoBrowser) { $runArgs += "--no-browser" }
& $Bin @runArgs
