# scripts/build.ps1 — Makefile targets for Windows without `make` (§8.3).
# CGO_ENABLED=0 ALWAYS (D1/ADR-0001: pure-Go SQLite driver, static binary).
# Usage: .\scripts\build.ps1 <build|matrix|test|vet|clean>
param(
    [Parameter(Position = 0)]
    [ValidateSet('build', 'matrix', 'test', 'vet', 'clean')]
    [string]$Target = 'build'
)

$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent $PSScriptRoot
$bin = Join-Path $repo 'bin'
$version = 'dev'  # TODO(M1.x): inject the real version in release (goreleaser)
$ldflags = "-s -w -X main.version=$version"

# GOOS/GOARCH matrix of the design (§8.3); windows/arm64 optional, excluded
# in milestone 1.
$targets = @('windows/amd64', 'darwin/arm64', 'darwin/amd64', 'linux/amd64', 'linux/arm64')

switch ($Target) {
    'build' {
        New-Item -ItemType Directory -Force -Path $bin | Out-Null
        $env:CGO_ENABLED = '0'
        go build -trimpath -ldflags $ldflags -o (Join-Path $bin 'scout.exe') ./cmd/scout
    }
    'matrix' {
        New-Item -ItemType Directory -Force -Path $bin | Out-Null
        foreach ($t in $targets) {
            $os, $arch = $t -split '/'
            $ext = if ($os -eq 'windows') { '.exe' } else { '' }
            Write-Host "== $os/$arch"
            $env:CGO_ENABLED = '0'
            $env:GOOS = $os
            $env:GOARCH = $arch
            go build -trimpath -ldflags $ldflags -o (Join-Path $bin "scout_${os}_${arch}${ext}") ./cmd/scout
            if ($LASTEXITCODE -ne 0) { throw "build failed: $os/$arch" }
        }
        Remove-Item Env:GOOS, Env:GOARCH -ErrorAction SilentlyContinue
        Get-ChildItem $bin
    }
    'test'  { go test -p 1 ./... }
    'vet'   { go vet ./... }
    'test-budget' { go test -p 1 ./internal/resbudget -count=1 -run TestResourceBudget -v }
    'criterion13'  { go test -p 1 ./internal/cli -count=1 -run 'TestCriterion13' -v }
    'clean' { if (Test-Path $bin) { Remove-Item -Recurse -Force $bin } }
}
if ($LASTEXITCODE -and $LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
