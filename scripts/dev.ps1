# Build and test helper for Windows.
# Finds Go and a 64-bit gcc, because libpg_query needs cgo.

param(
    [Parameter(Position = 0)]
    [ValidateSet('build', 'test', 'run', 'tidy', 'fmt', 'vet')]
    [string]$Task = 'build',

    [Parameter(ValueFromRemainingArguments = $true)]
    [string[]]$Rest
)

$ErrorActionPreference = 'Stop'

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    $candidate = Join-Path $env:USERPROFILE 'sdk\go\bin'
    if (Test-Path (Join-Path $candidate 'go.exe')) {
        $env:PATH = "$candidate;$env:PATH"
    } else {
        throw 'Go not found. Install it from https://go.dev/dl/ or add it to PATH.'
    }
}

# cgo needs a 64-bit toolchain. MinGW.org's 32-bit build fails with
# "64-bit mode not compiled in".
$gcc = Get-Command gcc -ErrorAction SilentlyContinue
$is64 = $false
if ($gcc) {
    $machine = & $gcc.Source -dumpmachine 2>$null
    $is64 = "$machine" -match 'x86_64|aarch64'
}
if (-not $is64) {
    $winlibs = Get-ChildItem "$env:LOCALAPPDATA\Microsoft\WinGet\Packages" -Directory -Filter 'BrechtSanders.WinLibs*' -ErrorAction SilentlyContinue |
        ForEach-Object { Get-ChildItem $_.FullName -Recurse -Filter gcc.exe -ErrorAction SilentlyContinue } |
        Where-Object { $_.FullName -match 'mingw64' } |
        Select-Object -First 1
    if ($winlibs) {
        $env:PATH = "$($winlibs.DirectoryName);$env:PATH"
        $env:CC = $winlibs.FullName
    } else {
        throw 'No 64-bit gcc found. Install it with: winget install -e --id BrechtSanders.WinLibs.POSIX.UCRT'
    }
}

$env:CGO_ENABLED = '1'

switch ($Task) {
    'build' {
        New-Item -ItemType Directory -Force bin | Out-Null
        go build -trimpath -ldflags '-s -w' -o bin/migrate-check.exe ./cmd/migrate-check
        Write-Host 'built bin/migrate-check.exe'
    }
    'test' { go test ./... }
    'run' { go run ./cmd/migrate-check @Rest }
    'tidy' { go mod tidy }
    'fmt' { gofmt -l . }
    'vet' { go vet ./... }
}
