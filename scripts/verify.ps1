param(
    [string]$GoExe = "go",
    [switch]$Race
)

$ErrorActionPreference = "Stop"
$ProjectRoot = Split-Path -Parent $PSScriptRoot
Push-Location $ProjectRoot
try {
    Write-Host "== Go toolchain ==" -ForegroundColor Cyan
    & $GoExe version
    if ($LASTEXITCODE -ne 0) { throw "Unable to execute Go: $GoExe" }

    Write-Host "== gofmt ==" -ForegroundColor Cyan
    $unformatted = & gofmt -l .
    if ($LASTEXITCODE -ne 0) { throw "gofmt failed" }
    if ($unformatted) {
        $unformatted | ForEach-Object { Write-Host "  $_" -ForegroundColor Red }
        throw "Some Go files are not formatted. Run: gofmt -w ."
    }

    Write-Host "== go vet ./... ==" -ForegroundColor Cyan
    & $GoExe vet ./...
    if ($LASTEXITCODE -ne 0) { throw "go vet failed" }

    Write-Host "== go test ./... ==" -ForegroundColor Cyan
    & $GoExe test ./...
    if ($LASTEXITCODE -ne 0) { throw "go test failed" }

    Write-Host "== go build ./... ==" -ForegroundColor Cyan
    & $GoExe build ./...
    if ($LASTEXITCODE -ne 0) { throw "go build failed" }

    if ($Race) {
        Write-Host "== go test -race ./... ==" -ForegroundColor Cyan
        & $GoExe test -race ./...
        if ($LASTEXITCODE -ne 0) {
            throw "Race tests failed. On Windows, install a supported C compiler and set CGO_ENABLED=1."
        }
    }

    Write-Host "All requested checks passed." -ForegroundColor Green
    if ($env:TEST_DSN) {
        Write-Host "TEST_DSN is set: PostgreSQL integration tests were included by the test suite." -ForegroundColor Green
    } else {
        Write-Host "TEST_DSN is not set: PostgreSQL integration tests were skipped." -ForegroundColor Yellow
    }
}
finally {
    Pop-Location
}
