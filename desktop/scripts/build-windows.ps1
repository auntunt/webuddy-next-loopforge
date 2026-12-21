param(
    [switch]$Installer,
    [string]$Arch = "amd64"
)

$ErrorActionPreference = "Stop"

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$DesktopDir = Split-Path -Parent $ScriptDir
$RootDir = Split-Path -Parent $DesktopDir

Write-Host "1/4 Building webuddy-companion.exe sidecar ($Arch)..." -ForegroundColor Cyan
Push-Location $RootDir
try {
    New-Item -ItemType Directory -Force -Path (Join-Path $RootDir "bin") | Out-Null
    $env:GOOS = "windows"
    $env:GOARCH = $Arch
    go build -trimpath -ldflags "-s -w" -o (Join-Path $RootDir "bin\webuddy-companion.exe") .\cmd\webuddy-companion
    if ($LASTEXITCODE -ne 0) { throw "go build webuddy-companion.exe failed" }
} finally {
    Pop-Location
}

Write-Host "2/4 Building native Wails Windows desktop app..." -ForegroundColor Cyan
$WailsBin = Get-Command wails -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Source
if (-not $WailsBin) {
    $GoPath = (go env GOPATH).Trim()
    $WailsBin = Join-Path $GoPath "bin\wails.exe"
}
if (-not (Test-Path $WailsBin)) {
    throw "wails CLI not found. Install via: go install github.com/wailsapp/wails/v2/cmd/wails@latest"
}

Push-Location $DesktopDir
try {
    $WailsArgs = @("build", "-clean", "-platform", "windows/$Arch")
    if ($Installer) {
        $WailsArgs += "-nsis"
    }
    & $WailsBin @WailsArgs
    if ($LASTEXITCODE -ne 0) { throw "wails build failed" }
} finally {
    Pop-Location
}

Write-Host "3/4 Bundling sidecar binary alongside Webuddy Companion.exe..." -ForegroundColor Cyan
$BinOut = Join-Path $DesktopDir "build\bin"
$ExePath = Join-Path $BinOut "Webuddy Companion.exe"
if (-not (Test-Path $ExePath)) {
    throw "Expected $ExePath after wails build"
}

$StageDir = Join-Path $BinOut "Webuddy-Companion-Windows-$Arch"
if (Test-Path $StageDir) { Remove-Item -Recurse -Force $StageDir }
New-Item -ItemType Directory -Force -Path $StageDir | Out-Null
Copy-Item -Force $ExePath (Join-Path $StageDir "Webuddy Companion.exe")
Copy-Item -Force (Join-Path $RootDir "bin\webuddy-companion.exe") (Join-Path $StageDir "webuddy-companion.exe")
Copy-Item -Force (Join-Path $RootDir "bin\webuddy-companion.exe") (Join-Path $BinOut "webuddy-companion.exe")

Write-Host "4/4 Creating portable Windows distribution zip..." -ForegroundColor Cyan
$ZipPath = Join-Path $BinOut "Webuddy-Companion-Windows-$Arch.zip"
if (Test-Path $ZipPath) { Remove-Item -Force $ZipPath }
Compress-Archive -Path (Join-Path $StageDir "*") -DestinationPath $ZipPath -Force

Write-Host "Done! Portable bundle: $ZipPath" -ForegroundColor Green
Write-Host "Tip: Run '.\webuddy-companion.exe install-protocol' once to enable webuddy:// links on Windows." -ForegroundColor Gray
