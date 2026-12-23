# start-offline.ps1
# 一键拉起「中心版 + 离线版」双实例，用于在本机联调中心 -> 离线的数据同步链路。
#
# 实例隔离（避免同步变成自己覆盖自己）：
#   - 中心版：端口 $CentralPort，数据库 = .env 中 PG_DSN 的 dbname，bucket = .env 默认
#   - 离线版：端口 $OfflinePort，数据库 = ${dbname}_offline，bucket = $OfflineBucket，
#             runtime workspace = $OfflineWorkspace，DEPLOY_MODE=offline 指向中心版
#
# 前提：已安装并启动 Docker Desktop（RustFS 走容器）、Go、PostgreSQL（Windows 服务）。
# 用法：powershell -ExecutionPolicy Bypass -File start-offline.ps1
#       可选参数见下方 param 块；就绪后加 -AutoPull 可自动触发一次同步验证。
#       默认同时起两个前端：5173 连中心版、5174 连离线版（-FrontendOfflinePort 0 可只起中心版前端）。

param(
    [int]   $CentralPort       = 8080,
    [int]   $OfflinePort       = 8081,
    [string]$PgService         = 'postgresql-x64-18',   # 本机 PostgreSQL Windows 服务名
    [int]   $PgPort            = 0,                     # 0 表示从 PG_DSN 读取
    [string]$ApiToken          = '',                    # 空则读 .env；仍空则用 dev-token（仅本地）
    [string]$CentralDbName     = '',                    # 空则从 .env 的 PG_DSN 解析
    [string]$OfflineDbName     = '',                    # 空则 ${CentralDbName}_offline
    [string]$OfflineBucket     = 'algorithm-files-offline',
    [string]$OfflineWorkspace  = '',                    # 空则 .\.runtime-offline
    [string]$FrontendDir         = (Join-Path (Split-Path -Parent $PSScriptRoot) 'awesome-web'),
    [int]   $FrontendPort        = 5173,                # 连中心版的前端 dev server 端口
    [int]   $FrontendOfflinePort = 5174,                # 连离线版的前端端口；设为 0 则不启动该前端
    [switch]$NoFrontend,                               # 跳过所有前端启动
    [switch]$SkipBuild,                                # 跳过 go build（exe 已存在且未改源码时）
    [switch]$AutoPull                                    # 双实例就绪后自动触发一次 pull 同步
)

$ErrorActionPreference = 'Stop'
$ScriptDir = $PSScriptRoot
$LogDir = Join-Path $env:LOCALAPPDATA 'AIPlatform\dev-logs'
New-Item -ItemType Directory -Path $LogDir -Force | Out-Null

# ---------- 辅助函数 ----------
function Fail([string]$msg) { Write-Host "ERROR: $msg" -ForegroundColor Red; exit 1 }

function Test-Port([int]$port) {
    $client = New-Object System.Net.Sockets.TcpClient
    try {
        $task = $client.ConnectAsync('127.0.0.1', $port)
        return ($task.Wait(400) -and $client.Connected)
    } catch { return $false } finally { $client.Close() }
}

function Wait-Port([int]$port, [int]$timeoutSec = 60) {
    $deadline = (Get-Date).AddSeconds($timeoutSec)
    while ((Get-Date) -lt $deadline) { if (Test-Port $port) { return $true }; Start-Sleep -Milliseconds 500 }
    return $false
}

function Wait-Ready([string]$url, [int]$timeoutSec = 60) {
    $deadline = (Get-Date).AddSeconds($timeoutSec)
    while ((Get-Date) -lt $deadline) {
        try {
            $r = Invoke-WebRequest -Uri $url -UseBasicParsing -TimeoutSec 3
            if ($r.StatusCode -eq 200) { return $true }
        } catch {}
        Start-Sleep -Milliseconds 800
    }
    return $false
}

# 从 .env 读取指定 KEY 的值（简单逐行解析，支持 # 注释与前后空格）。
function Get-EnvValue([string]$key) {
    $path = Join-Path $ScriptDir '.env'
    if (-not (Test-Path $path)) { return $null }
    foreach ($line in Get-Content $path -ErrorAction SilentlyContinue) {
        $t = $line.Trim()
        if ($t -eq '' -or $t.StartsWith('#')) { continue }
        $idx = $t.IndexOf('=')
        if ($idx -gt 0) {
            $k = $t.Substring(0, $idx).Trim()
            if ($k -eq $key) { return $t.Substring($idx + 1).Trim() }
        }
    }
    return $null
}

# 从 PG_DSN 中解析 dbname=xxx；DSN 形如 "host=127.0.0.1 port=54329 user=postgres dbname=algorithm-online sslmode=disable"
function Resolve-DbName([string]$dsn) {
    if ($dsn -match '(?i)(?:^|\s)dbname\s*=\s*(?:''([^'']+)''|([^\s;]+))') {
        if ($Matches[1]) { return $Matches[1] }
        return $Matches[2]
    }
    return $null
}

# 定位 psql.exe（PostgreSQL 安装目录，优先高版本）。
function Find-Psql {
    foreach ($v in @('18', '17', '16', '15', '14')) {
        $p = "C:\Program Files\PostgreSQL\$v\bin\psql.exe"
        if (Test-Path $p) { return $p }
    }
    $cmd = Get-Command psql.exe -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }
    return $null
}

# 启动一个前端 dev server，将 /api 代理到指定后端。返回是否就绪。
# 每个前端实例只能代理一个后端（由 VITE_BACKEND_TARGET 决定，见 vite.config.js），
# 因此中心版、离线版需要各起一个前端，用不同端口区分访问入口。
function Start-FrontendDev([int]$port, [string]$target, [string]$label) {
    Write-Host "  启动前端[$label] (Vite, :$port -> $target) ..." -ForegroundColor Cyan
    # 仅复用代理到对应部署模式的前端，其他端口冲突由调用方处理。
    if (Test-Port $port) {
        if ((Get-PlatformMode $port) -ne (Get-PlatformMode ([Uri]$target).Port) -or
            -not (Wait-Ready "http://127.0.0.1:$port/ready" 5)) { Fail "前端端口 :$port 已被占用。" }
        Write-Host "  复用前端[$label] -> http://127.0.0.1:$port/"
        return $true
    }
    # VITE_ 前缀变量会被 Vite 暴露给客户端（覆盖 .env.development）：
    #   VITE_BACKEND_TARGET -> vite.config.js 的 /api 代理目标
    #   VITE_API_TOKEN       -> src/utils/request.js 注入的 Bearer token（与后端 auth.token 一致）
    $env:VITE_BACKEND_TARGET = $target
    $env:VITE_API_TOKEN = $ApiToken
    $npmPath = 'C:\Program Files\nodejs\npm.cmd'
    if (-not (Test-Path $npmPath)) { $npmPath = (Get-Command npm.cmd -ErrorAction SilentlyContinue).Source }
    if (-not $npmPath) { Write-Host "    未找到 npm.cmd，跳过前端[$label]。" -ForegroundColor Red; return $false }
    $argsForNpm = '/d /s /c ""{0}" run dev -- --host 127.0.0.1 --port {1} --strictPort"' -f $npmPath, $port
    Start-Process -FilePath $env:ComSpec -WorkingDirectory $FrontendDir -ArgumentList $argsForNpm -WindowStyle Hidden `
        -RedirectStandardOutput (Join-Path $LogDir "offline-frontend-$port.out.log") `
        -RedirectStandardError (Join-Path $LogDir "offline-frontend-$port.err.log")
    # 检查网页加载及后端代理。
    if ((Wait-Ready "http://127.0.0.1:$port/" 30) -and (Wait-Ready "http://127.0.0.1:$port/ready" 10)) {
        Write-Host "    前端[$label] 就绪 -> http://127.0.0.1:$port/  (代理 $target)" -ForegroundColor Green
        return $true
    } else {
        Write-Host "    前端[$label] 未就绪，请查看 $LogDir。" -ForegroundColor Red
        return $false
    }
}

function Get-PlatformMode([int]$port) {
    try {
        $r = Invoke-RestMethod -Uri "http://127.0.0.1:$port/health" -TimeoutSec 3
        if ($r.code -eq 0) { return $r.data.deployMode }
    } catch {}
}

# ---------- 1) 解析配置（.env + 参数） ----------
Write-Host "[1/7] 解析配置..." -ForegroundColor Cyan
$envPgDsn = Get-EnvValue 'PG_DSN'
if (-not $envPgDsn) { Fail '未在 .env 中找到 PG_DSN，请先按 .env.example 配置 .env。' }
$envPgDsn = $envPgDsn.Trim([char]34,[char]39)
$pgUri = $null
$pgUser = 'postgres'
$pgHost = '127.0.0.1'
$pgPassword = $null
if ($envPgDsn -match '^postgres(?:ql)?://') {
    if (-not [Uri]::TryCreate($envPgDsn, [UriKind]::Absolute, [ref]$pgUri)) { Fail 'PG_DSN 的 PostgreSQL URL 无效。' }
    if ($pgUri.Host) { $pgHost = $pgUri.Host }
    $credentials = $pgUri.UserInfo.Split(':', 2)
    if ($credentials[0]) { $pgUser = [Uri]::UnescapeDataString($credentials[0]) }
    if ($credentials.Count -gt 1) { $pgPassword = [Uri]::UnescapeDataString($credentials[1]) }
    if ($PgPort -le 0) { $PgPort = $pgUri.Port }
} else {
    if ($envPgDsn -match '(?:^|\s)host\s*=\s*([^\s;]+)') { $pgHost = $Matches[1].Trim("'") }
    if ($envPgDsn -match '(?:^|\s)user\s*=\s*([^\s;]+)') { $pgUser = $Matches[1].Trim("'") }
    if ($envPgDsn -match '(?:^|\s)password\s*=\s*(?:''([^'']*)''|([^\s;]+))') {
        $pgPassword = if ($Matches.ContainsKey(2)) { $Matches[2] } else { $Matches[1] }
    }
    if ($PgPort -le 0 -and $envPgDsn -match '(?:^|\s)port\s*=\s*(\d+)') { $PgPort = [int]$Matches[1] }
}
if ($PgPort -le 0) { $PgPort = 5432 }

if (-not $CentralDbName) {
    $CentralDbName = if ($pgUri) { [Uri]::UnescapeDataString($pgUri.AbsolutePath.TrimStart('/')) } else { Resolve-DbName $envPgDsn }
    if (-not $CentralDbName) { Fail '无法从 PG_DSN 解析数据库名。' }
}
if (-not $OfflineDbName) {
    # 命名约定：中心库 xxx-online 对应离线库 xxx-offline（如 algorithm-online / algorithm-offline）；
    # 中心库名不含 online 后缀时回退到 ${name}_offline（如 dapr / dapr_offline），兼容旧命名。
    if ($CentralDbName -match '(?i)online$') {
        $OfflineDbName = $CentralDbName -replace '(?i)online$', 'offline'
    } else {
        $OfflineDbName = "${CentralDbName}_offline"
    }
}

if (-not $ApiToken) { $ApiToken = Get-EnvValue 'API_TOKEN' }
if (-not $ApiToken) {
    $ApiToken = 'dev-token'
    Write-Host '  警告：.env 中 API_TOKEN 为空，联调使用 dev-token（仅本地，生产禁止）。' -ForegroundColor Yellow
}
if (-not $OfflineWorkspace) { $OfflineWorkspace = Join-Path $ScriptDir '.runtime-offline' }

if ($CentralPort -eq $OfflinePort -or $CentralDbName -eq $OfflineDbName) { Fail '中心版和离线版须使用不同端口和数据库。' }
function Get-NodeDsn([string]$dbName) {
    if ($pgUri) {
        $builder = [UriBuilder]::new($pgUri)
        $builder.Port = $PgPort
        $builder.Path = '/' + [Uri]::EscapeDataString($dbName)
        return $builder.Uri.AbsoluteUri
    }
    $escapedName = $dbName.Replace('\','\\').Replace("'","\'")
    return "$envPgDsn port=$PgPort dbname='$escapedName'"
}
$centralPgDsn = Get-NodeDsn $CentralDbName
$offlinePgDsn = Get-NodeDsn $OfflineDbName
$reuseCentral = Test-Port $CentralPort
$reuseOffline = Test-Port $OfflinePort
if ($reuseCentral -and (Get-PlatformMode $CentralPort) -ne 'central') { Fail "中心版端口 :$CentralPort 已被占用。" }
if ($reuseOffline -and (Get-PlatformMode $OfflinePort) -ne 'offline') { Fail "离线版端口 :$OfflinePort 已被占用。" }

Write-Host "  中心库=$CentralDbName  离线库=$OfflineDbName  离线bucket=$OfflineBucket" -ForegroundColor DarkGray
Write-Host "  中心地址=http://127.0.0.1:$CentralPort" -ForegroundColor DarkGray

# ---------- 2) PostgreSQL ----------
Write-Host "[2/7] 检查 PostgreSQL (127.0.0.1:$PgPort) ..." -ForegroundColor Cyan
if (-not (Wait-Port $PgPort 5)) {
    Write-Host "  PostgreSQL 未监听 $PgPort，尝试启动服务 $PgService ..." -ForegroundColor Yellow
    try { Start-Service -Name $PgService -ErrorAction Stop } catch { Write-Host "  启动服务失败：$_" -ForegroundColor Red }
    if (-not (Wait-Port $PgPort 20)) { Fail "PostgreSQL 仍不可用（:$PgPort），后端将连不上数据库。" }
}
Write-Host '  PostgreSQL 已就绪。' -ForegroundColor Green

# 创建离线库（若不存在）
$psql = Find-Psql
if (-not $psql) { Fail '未找到 psql.exe，无法创建离线数据库。请安装 PostgreSQL 或将其加入 PATH。' }
$oldPgPassword = $env:PGPASSWORD
$psqlArgs = @('-X', '-w', '-h', $pgHost, '-p', "$PgPort", '-U', $pgUser, '-d', 'postgres', '-v', 'ON_ERROR_STOP=1')
try {
    if ($null -ne $pgPassword) { $env:PGPASSWORD = $pgPassword }
    $nameLiteral = $OfflineDbName.Replace("'", "''")
    $dbExists = & $psql @psqlArgs -tAc "SELECT 1 FROM pg_database WHERE datname='$nameLiteral';"
    if ($LASTEXITCODE -ne 0) { Fail '无法查询 PostgreSQL，请检查 PG_DSN。' }
    if ($dbExists -ne '1') {
        $dbIdentifier = $OfflineDbName.Replace('"','""')
        "CREATE DATABASE `"$dbIdentifier`";" | & $psql @psqlArgs | Out-Null
        if ($LASTEXITCODE -ne 0) { Fail "创建离线数据库 $OfflineDbName 失败。" }
        Write-Host "  已创建离线数据库 $OfflineDbName。" -ForegroundColor Green
    } else {
        Write-Host "  离线数据库 $OfflineDbName 已存在。" -ForegroundColor DarkGray
    }
} finally { $env:PGPASSWORD = $oldPgPassword }

# ---------- 3) RustFS ----------
Write-Host '[3/7] 启动/确认 RustFS (Docker, :9000) ...' -ForegroundColor Cyan
$containers = & docker ps -a --format '{{.Names}}'
if ($LASTEXITCODE -ne 0) { Fail 'Docker 不可用，请启动 Docker Desktop 并等待引擎就绪。' }
if ($containers -contains 'rustfs') {
    $containerRunning = & docker inspect --format '{{.State.Running}}' rustfs
    if ($LASTEXITCODE -ne 0) { Fail '无法查看 RustFS 容器状态。' }
    if ($containerRunning -ne 'true') {
        & docker start rustfs | Out-Null
        if ($LASTEXITCODE -ne 0) { Fail '无法启动现有 RustFS 容器。' }
    }
    Write-Host '  复用现有 RustFS 容器。'
} else {
    & powershell.exe -NoProfile -ExecutionPolicy Bypass -File (Join-Path $ScriptDir 'start-rustfs-docker.ps1')
    if ($LASTEXITCODE -ne 0) { Fail 'RustFS 启动失败。' }
}
if (-not (Wait-Port 9000 60)) { Fail 'RustFS 未监听 9000。' }
Write-Host '  RustFS 已就绪。' -ForegroundColor Green

# ---------- 4) 编译后端 ----------
$exe = Join-Path $ScriptDir 'awesome-platform.exe'
if ($reuseCentral -and $reuseOffline) {
    Write-Host '[4/7] 两个后端正在运行，复用现有进程。'
} elseif ($SkipBuild -and (Test-Path $exe)) {
    Write-Host '[4/7] 跳过编译（-SkipBuild），复用现有 awesome-platform.exe。' -ForegroundColor DarkGray
} else {
    Write-Host '[4/7] 编译后端 awesome-platform.exe ...' -ForegroundColor Cyan
    Push-Location $ScriptDir
    try {
        go build -o awesome-platform.exe .
        if ($LASTEXITCODE -ne 0) { Fail 'go build 失败，请检查上方报错。' }
    } finally { Pop-Location }
    Write-Host '  编译完成。' -ForegroundColor Green
}

# ---------- 5) 启动中心版 + 离线版 ----------
Write-Host "[5/7] 启动中心版（:$CentralPort）与离线版（:$OfflinePort）..." -ForegroundColor Cyan

# 公共：API_TOKEN 两个实例都需要（中心鉴权 + 离线调中心 / 离线本地鉴权）
$env:API_TOKEN = $ApiToken
$env:SERVER_HOST = '127.0.0.1'

# 5.1 中心版：复用现有实例，或按指定端口和数据库启动。
if ($reuseCentral) {
    Write-Host "  复用中心版 -> :$CentralPort"
} else {
    $env:DEPLOY_MODE = 'central'
    $env:SERVER_PORT = "$CentralPort"
    $env:PG_DSN = $centralPgDsn
    Start-Process -FilePath $exe -WorkingDirectory $ScriptDir -WindowStyle Hidden `
        -RedirectStandardOutput (Join-Path $LogDir 'offline-script-central.out.log') `
        -RedirectStandardError (Join-Path $LogDir 'offline-script-central.err.log')
}

# 5.2 离线版：覆盖变量。Start-Process 继承当前进程环境，中心版已启动不受后续修改影响。
$env:DEPLOY_MODE      = 'offline'
$env:SERVER_PORT      = "$OfflinePort"
$env:PG_DSN           = $offlinePgDsn
$env:S3_BUCKET        = $OfflineBucket
$env:SYNC_CENTRAL_URL = "http://127.0.0.1:$CentralPort"
$env:SYNC_TOKEN       = $ApiToken
$env:RUNTIME_WORKSPACE = $OfflineWorkspace
# 确保离线版不读到中心版残留的 workspace 之外的变量：SERVER_PORT 已覆盖。
if ($reuseOffline) {
    Write-Host "  复用离线版 -> :$OfflinePort"
} else {
    Start-Process -FilePath $exe -WorkingDirectory $ScriptDir -WindowStyle Hidden `
        -RedirectStandardOutput (Join-Path $LogDir 'offline-script-backend.out.log') `
        -RedirectStandardError (Join-Path $LogDir 'offline-script-backend.err.log')
}

# ---------- 6) 等待就绪 ----------
Write-Host '[6/7] 等待双实例 /ready ...' -ForegroundColor Cyan
if (Wait-Port $CentralPort 90) {
    if (Wait-Ready "http://127.0.0.1:$CentralPort/ready" 60) {
        Write-Host "  中心版 /ready OK (http://127.0.0.1:$CentralPort)" -ForegroundColor Green
    } else { Fail "中心版 /ready 未通过。日志目录：$LogDir" }
} else { Fail "中心版 :$CentralPort 未监听。日志目录：$LogDir" }

if (Wait-Port $OfflinePort 90) {
    if (Wait-Ready "http://127.0.0.1:$OfflinePort/ready" 60) {
        Write-Host "  离线版 /ready OK (http://127.0.0.1:$OfflinePort)" -ForegroundColor Green
    } else { Fail "离线版 /ready 未通过。日志目录：$LogDir" }
} else { Fail "离线版 :$OfflinePort 未监听。日志目录：$LogDir" }

# ---------- 可选：自动触发一次 pull 同步 ----------
if ($AutoPull) {
    Write-Host ''
    Write-Host '[AutoPull] 触发离线版 -> 中心版同步 ...' -ForegroundColor Cyan
    try {
        $headers = @{ Authorization = "Bearer $ApiToken"; 'Content-Type' = 'application/json' }
        $r = Invoke-RestMethod -Uri "http://127.0.0.1:$OfflinePort/api/v1/sync/pull" -Method Post -Headers $headers -TimeoutSec 300
        if ($r.code -ne 0) { Fail '离线同步未成功。' }
        $r | ConvertTo-Json -Depth 8
    } catch {
        Write-Host "  pull 失败：$($_.Exception.Message)" -ForegroundColor Red
        if ($_.ErrorDetails) { Write-Host $_.ErrorDetails.Message -ForegroundColor Red }
        exit 1
    }
}

# ---------- 7) 前端（中心版 + 离线版各一个） ----------
if ($NoFrontend) {
    Write-Host '[7/7] 已通过 -NoFrontend 跳过前端。' -ForegroundColor DarkGray
} elseif (-not (Test-Path (Join-Path $FrontendDir 'package.json'))) {
    Write-Host "[7/7] 未找到前端（$FrontendDir 内无 package.json），跳过前端启动。" -ForegroundColor Yellow
    Write-Host "       如需启动前端，请用 -FrontendDir 指定目录后重跑，或加 -NoFrontend 静默。" -ForegroundColor Yellow
} else {
    Write-Host '[7/7] 启动前端（中心版、离线版各起一个，端口区分访问入口）...' -ForegroundColor Cyan

    # node_modules 缺失则安装（走 npmmirror，避免外网慢）—— 两个前端共享同一份依赖，只装一次。
    if (-not (Test-Path (Join-Path $FrontendDir 'node_modules'))) {
        Write-Host '  node_modules 缺失，先 npm install（npmmirror）...' -ForegroundColor Yellow
        $npmPath = 'C:\Program Files\nodejs\npm.cmd'
        if (-not (Test-Path $npmPath)) { $npmPath = (Get-Command npm.cmd -ErrorAction SilentlyContinue).Source }
        if (-not $npmPath) { Fail '未找到 npm.cmd，无法安装前端依赖。请安装 Node.js 并加入 PATH。' }
        Push-Location -LiteralPath $FrontendDir
        try {
            & $npmPath install --registry=https://registry.npmmirror.com
            if ($LASTEXITCODE -ne 0) { Fail 'npm install 执行失败。' }
        } finally { Pop-Location }
    }

    # 中心版前端：管理算法/版本/发布（写操作都在中心）
    if (-not (Start-FrontendDev $FrontendPort "http://127.0.0.1:$CentralPort" '中心版')) { Fail "中心版前端未就绪。日志目录：$LogDir" }
    # 离线版前端：查看同步数据、触发一键同步（-FrontendOfflinePort 0 则不启动）
    if ($FrontendOfflinePort -gt 0) {
        if (-not (Start-FrontendDev $FrontendOfflinePort "http://127.0.0.1:$OfflinePort" '离线版')) { Fail "离线版前端未就绪。日志目录：$LogDir" }
    }
}

Write-Host ''
Write-Host '完成。全部服务运行中：' -ForegroundColor Green
Write-Host "  中心版后端：http://localhost:$CentralPort   (deployMode=central)"
Write-Host "  离线版后端：http://localhost:$OfflinePort   (deployMode=offline -> 中心)"
if (-not $NoFrontend -and (Test-Path (Join-Path $FrontendDir 'package.json'))) {
    Write-Host "  前端（中心版）：http://localhost:$FrontendPort/    -> 代理中心版 :$CentralPort  【管算法 / 发版本】"
    if ($FrontendOfflinePort -gt 0) {
        Write-Host "  前端（离线版）：http://localhost:$FrontendOfflinePort/    -> 代理离线版 :$OfflinePort  【看同步 / 一键同步】"
    }
}
Write-Host "  日志目录：$LogDir"
