# 一次性分批提交脚本：按主题把当前工作区变更提交为 5 个 commit。
# 用法（在项目根目录）：powershell -ExecutionPolicy Bypass -File commit-work.ps1
# 说明：只提交本地、不 push；提交后请自行 review `git log --oneline`。
# 注意：中间几个 commit 单独 checkout 可能编译不过（模块改名与 GORM 重构天然跨文件），
#       最终 HEAD 是完整可编译的（已全量验证）。

$ErrorActionPreference = 'Stop'

function Invoke-Commit([string]$message, [string[]]$paths) {
    git add -A @paths
    if ($LASTEXITCODE -ne 0) { throw "git add failed for: $paths" }
    git commit -m $message --quiet
    if ($LASTEXITCODE -ne 0) { throw "git commit failed: $message" }
    Write-Host "committed: $message" -ForegroundColor Green
}

Invoke-Commit 'refactor: replace SQL mapper repository with GORM' @(
    'go.mod', 'go.sum', 'main.go',
    'internal/repository',
    'internal/domain/do/entity/algorithm_do.go',
    'internal/domain/do/entity/algorithm_version_do.go',
    'internal/domain/port/repository.go',
    'internal/idgen', 'internal/paging', 'pkg/utils'
)

Invoke-Commit 'fix(runtime): version swap on publish, rollback relaunch, instance logs, parallel staging, port cleanup' @(
    'internal/runtime'
)

Invoke-Commit 'feat(domain): publish rollback relaunch, session touch throttle, version delete cleanup, raw-message decoration, keyset cursors' @(
    'internal/app', 'internal/domain'
)

Invoke-Commit 'feat(api): keyset pagination, per-IP rate limit, trusted proxies, S3 retry, pg_trgm indexes' @(
    'internal/handler', 'internal/router', 'internal/middleware', 'internal/metrics',
    'internal/filestorage', 'internal/config', 'pkg/response', 'config.yaml'
)

Invoke-Commit 'chore: module rename to algorithm-platform, colocated tests, CI hardening, docs' @(
    '.github', 'README.md', '.gitignore', 'docs', 'start-dev.ps1', 'start-rustfs-docker.ps1'
)

Write-Host ''
Write-Host 'Done. Remaining changes (should be none):' -ForegroundColor Cyan
git status --short
