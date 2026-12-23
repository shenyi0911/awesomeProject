# start-dev.ps1
# 一键开发启动器：PostgreSQL -> RustFS(Docker) -> Go 后端 -> Vue 前端。
# 说明：算法执行层由 Dapr 拉起（dapr run 挂 sidecar，网关经 /v1.0/invoke 转发）；
#       仓储直连 PostgreSQL；算法文件存 RustFS（S3 兼容，Docker 容器常驻，命名卷 rustfs-data 持久化）。
# 前提：已安装并启动 Docker Desktop（RustFS 走容器）、Go、Node。
# 用法：powershell -ExecutionPolicy Bypass -File start-dev.ps1
#       可选参数：-FrontendDir "前端目录" -PgService "PostgreSQL服务名" -PgPort 5432

param(
    [string]$FrontendDir = (Join-Path (Split-Path -Parent $PSScriptRoot) 'awesome-web'),
    [string]$PgService = 'postgresql-x64-18',
    [Alias('PostgresPort')]
    [ValidateRange(1, 65535)]
    [int]$PgPort
)

$ErrorActionPreference = 'Stop'

function Get-DevSetting([string]$name) {
    $value = [Environment]::GetEnvironmentVariable($name, 'Process')
    if ($null -ne $value) { return $value }
    $envFile = if ($env:ENV_FILE) { $env:ENV_FILE } else { '.env' }
    if (-not [System.IO.Path]::IsPathRooted($envFile)) {
        $envFile = Join-Path $PSScriptRoot $envFile
    }
    if (Test-Path -LiteralPath $envFile -PathType Leaf) {
        $pattern = '^\s*(?:export\s+)?' + [regex]::Escape($name) + '\s*=\s*(.*)$'
        foreach ($line in Get-Content -LiteralPath $envFile -Encoding UTF8) {
            if ($line -match $pattern) { return $Matches[1].Trim().Trim([char]34, [char]39) }
        }
    }
}

function Get-PostgresPort {
    $dsn = Get-DevSetting 'PG_DSN'
    $dsnUri = $null
    if ($dsn -match '^postgres(?:ql)?://' -and
        [uri]::TryCreate($dsn, [UriKind]::Absolute, [ref]$dsnUri) -and $dsnUri.Port -gt 0) {
        return $dsnUri.Port
    }
    if ($dsn -match '(?:^|\s)port\s*=\s*[''"]?(\d+)(?=[''"]|\s|$)') { return [int]$Matches[1] }
    return 5432
}

# 静默 TCP 探测：不用 Test-NetConnection（慢且刷进度条），直接连端口。
function Test-Port([int]$port) {
    $client = New-Object System.Net.Sockets.TcpClient
    try {
        $task = $client.ConnectAsync('127.0.0.1', $port)
        return ($task.Wait(400) -and $client.Connected)
    } catch {
        return $false
    } finally {
        $client.Close()
    }
}

function Wait-Until([scriptblock]$check, [int]$timeoutSec, [System.Diagnostics.Process]$process) {
    $deadline = (Get-Date).AddSeconds($timeoutSec)
    while ((Get-Date) -lt $deadline) {
        if (& $check) { return $true }
        if ($process -and $process.HasExited) { return $false }
        Start-Sleep -Milliseconds 500
    }
    return $false
}

function Assert-Command([string]$name) {
    $cmd = Get-Command $name -ErrorAction SilentlyContinue
    if (-not $cmd) { throw "未找到命令 '$name'，请确认已加入 PATH 后再运行本脚本。" }
    return $cmd.Source
}

function Test-PlatformStatus([string]$url, [string]$status) {
    try {
        $result = Invoke-RestMethod -Uri $url -TimeoutSec 2
        return ($result.code -eq 0 -and $result.data.status -eq $status)
    } catch {
        return $false
    }
}

function Test-FrontendPage([int]$port) {
    try {
        $page = Invoke-WebRequest -Uri "http://127.0.0.1:$port/" -UseBasicParsing -TimeoutSec 2
        return ($page.StatusCode -eq 200 -and $page.Content.Contains('/src/main.js') -and
            $page.Content.Contains('/@vite/client'))
    } catch {
        return $false
    }
}

function Test-RustFS {
    $statusCode = & curl.exe --noproxy '*' --silent --max-time 2 --output NUL `
        --write-out '%{http_code}' 'http://127.0.0.1:9000/'
    return ($LASTEXITCODE -eq 0 -and $statusCode -in @('200', '401', '403'))
}

if (-not $PSBoundParameters.ContainsKey('PgPort')) { $PgPort = Get-PostgresPort }
$backendPort = Get-DevSetting 'SERVER_PORT'
if (-not $backendPort) { $backendPort = 8080 }
$beUrl = "http://127.0.0.1:$backendPort"
$goPath = Assert-Command 'go'
$logDir = Join-Path $env:LOCALAPPDATA 'AIPlatform\dev-logs'
New-Item -ItemType Directory -Path $logDir -Force | Out-Null

Write-Host "[1/4] 检查 PostgreSQL (127.0.0.1:$PgPort) ..." -ForegroundColor Cyan
if (-not (Test-Port $PgPort)) {
    Write-Host "  PostgreSQL 未监听 $PgPort，尝试启动服务 $PgService ..." -ForegroundColor Yellow
    Start-Service -Name $PgService
    if (-not (Wait-Until { Test-Port $PgPort } 20)) {
        throw "PostgreSQL 未监听 127.0.0.1:$PgPort，请检查 PG_DSN 和服务 $PgService。"
    }
}
Write-Host '  PostgreSQL 已监听。' -ForegroundColor Green

Write-Host '[2/4] 检查 RustFS (Docker, :9000) ...' -ForegroundColor Cyan
$containers = & docker ps -a --format '{{.Names}}'
if ($LASTEXITCODE -ne 0) { throw 'Docker 不可用，请启动 Docker Desktop 并等待引擎就绪。' }
if ($containers -notcontains 'rustfs') {
    & powershell.exe -NoProfile -ExecutionPolicy Bypass -File "$PSScriptRoot\start-rustfs-docker.ps1"
    if ($LASTEXITCODE -ne 0) { throw 'RustFS 启动脚本执行失败。' }
} else {
    $running = & docker inspect --format '{{.State.Running}}' rustfs
    if ($LASTEXITCODE -ne 0) { throw '无法读取 RustFS 容器状态。' }
    if ($running -ne 'true') {
        & docker start rustfs | Out-Null
        if ($LASTEXITCODE -ne 0) { throw '无法启动现有 RustFS 容器。' }
    }
    Write-Host '  复用现有 RustFS 容器。'
}
if (-not (Wait-Until { Test-RustFS } 60)) {
    throw 'RustFS 未通过 HTTP 检查，请查看 docker logs rustfs。'
}
Write-Host '  RustFS 已就绪。' -ForegroundColor Green

$beProcess = $null
Write-Host "[3/4] 启动后端 (Go, :$backendPort) ..." -ForegroundColor Cyan
if (Test-Port $backendPort) {
    if (-not (Test-PlatformStatus "$beUrl/health" 'up')) {
        throw "端口 $backendPort 已有监听进程，平台健康检查未通过。请确认该端口用途。"
    }
    Write-Host '  复用已启动的后端。'
} else {
    $beProcess = Start-Process -FilePath $goPath -WorkingDirectory $PSScriptRoot -ArgumentList 'run', '.' `
        -WindowStyle Hidden -PassThru -RedirectStandardOutput (Join-Path $logDir 'backend.out.log') `
        -RedirectStandardError (Join-Path $logDir 'backend.err.log')
}
if (-not (Wait-Until { Test-PlatformStatus "$beUrl/ready" 'ready' } 90 $beProcess)) {
    throw "后端未通过 /ready 检查。日志目录：$logDir"
}
Write-Host '  后端已就绪。' -ForegroundColor Green

if (-not $FrontendDir -or -not (Test-Path -LiteralPath (Join-Path $FrontendDir 'package.json') -PathType Leaf)) {
    Write-Host '[4/4] 跳过前端。可用 -FrontendDir 指定含 package.json 的目录。' -ForegroundColor Yellow
    Write-Host "  后端：$beUrl/ready"
    Write-Host "  日志：$logDir"
    return
}

Write-Host '[4/4] 启动前端 (Vite) ...' -ForegroundColor Cyan
$fePort = $null
$freeFePort = $null
foreach ($port in 5173..5183) {
    if (Test-Port $port) {
        if ($backendPort -eq 8080 -and (Test-FrontendPage $port) -and
            (Test-PlatformStatus "http://127.0.0.1:$port/ready" 'ready')) {
            $fePort = $port
            Write-Host '  复用已启动的前端。'
            break
        }
    } elseif (-not $freeFePort) {
        $freeFePort = $port
    }
}
if (-not $fePort) {
    if (-not $freeFePort) { throw '前端端口 5173 至 5183 均已占用。' }
    $npmPath = 'C:\Program Files\nodejs\npm.cmd'
    if (-not (Test-Path -LiteralPath $npmPath)) { $npmPath = Assert-Command 'npm.cmd' }
    if (-not (Test-Path -LiteralPath (Join-Path $FrontendDir 'node_modules\vite\package.json'))) {
        Write-Host '  安装前端依赖 ...'
        Push-Location -LiteralPath $FrontendDir
        try {
            & $npmPath install --registry=https://registry.npmmirror.com
            if ($LASTEXITCODE -ne 0) { throw 'npm install 执行失败。' }
        } finally {
            Pop-Location
        }
    }
    $fePort = $freeFePort
    $npmArgs = '/d /s /c ""{0}" run dev -- --host 127.0.0.1 --port {1} --strictPort"' -f $npmPath, $fePort
    $previousBackendTarget = $env:VITE_BACKEND_TARGET
    $env:VITE_BACKEND_TARGET = $beUrl
    try {
        $feProcess = Start-Process -FilePath $env:ComSpec -WorkingDirectory $FrontendDir -ArgumentList $npmArgs `
            -WindowStyle Hidden -PassThru -RedirectStandardOutput (Join-Path $logDir "frontend-$fePort.out.log") `
            -RedirectStandardError (Join-Path $logDir "frontend-$fePort.err.log")
    } finally {
        $env:VITE_BACKEND_TARGET = $previousBackendTarget
    }
    if (-not (Wait-Until { Test-FrontendPage $fePort } 30 $feProcess)) {
        throw "前端页面未通过启动检查。日志目录：$logDir"
    }
}
$feUrl = "http://127.0.0.1:$fePort"
if (-not (Wait-Until { Test-PlatformStatus "$feUrl/ready" 'ready' } 15)) {
    throw "前端代理未通过 /ready 检查。日志目录：$logDir"
}

Write-Host ''
Write-Host '开发环境已通过启动检查。' -ForegroundColor Green
Write-Host "  后端：$beUrl/ready"
Write-Host "  前端：$feUrl/"
Write-Host "  日志：$logDir"
