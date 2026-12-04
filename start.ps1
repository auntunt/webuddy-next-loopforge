<#
.SYNOPSIS
  Webuddy 2.0 native Windows PowerShell installer & lifecycle manager (Docker Desktop, no WSL required).
.DESCRIPTION
  Usage:
    .\start.ps1            Install/start Webuddy in the background (default)
    .\start.ps1 status     Show container status
    .\start.ps1 logs       Follow platform logs
    .\start.ps1 stop       Stop containers (keep data)
    .\start.ps1 down       Remove containers (keep volumes and data)
    .\start.ps1 restart    Restart platform container
    .\start.ps1 pull       Pull latest published image, recreate, and apply schema migrations
    .\start.ps1 dev        Build this checkout from source (compose.dev.yaml) and start
    .\start.ps1 release    Switch a source-built installation back to published GHCR image
    .\start.ps1 verify     Check /api/health endpoint
    .\start.ps1 uninstall  Stop and remove containers + Docker volumes (interactive confirmation)

  Environment overrides:
    $env:MIRROR = "ghcr.nju.edu.cn"   # or "ghcr.io"
    $env:AGENTFLOW_HTTP_PORT = "8090"
    $env:WEBUDDY_MYSQL_PORT  = "33315"
#>
[CmdletBinding()]
param(
  [Parameter(Position = 0)]
  [string]$Command = "up",
  [Parameter(Position = 1, ValueFromRemainingArguments = $true)]
  [string[]]$Rest
)

$ErrorActionPreference = "Stop"
Set-StrictMode -Version Latest

# Force TLS 1.2+ on Windows PowerShell 5.1
try {
  [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {}

$RepoRoot = Split-Path -Parent $MyInvocation.MyCommand.Path
Set-Location $RepoRoot

function Write-Step([string]$Message) {
  Write-Host "`n> $Message" -ForegroundColor Cyan
}

function Fail([string]$Message) {
  Write-Host "`n[ERROR] $Message" -ForegroundColor Red
  exit 1
}

function New-RandomHex([int]$Bytes = 24) {
  $buf = New-Object byte[] $Bytes
  $rng = [System.Security.Cryptography.RandomNumberGenerator]::Create()
  try { $rng.GetBytes($buf) } finally { $rng.Dispose() }
  return ([BitConverter]::ToString($buf) -replace '-', '').ToLowerInvariant()
}

function Invoke-DockerQuiet([string[]]$ArgsList) {
  $prev = $ErrorActionPreference
  $ErrorActionPreference = "Continue"
  try {
    & docker @ArgsList 2>&1 | Out-Null
    return $LASTEXITCODE
  } finally {
    $ErrorActionPreference = $prev
  }
}

function Invoke-DockerLive([string[]]$ArgsList) {
  $prev = $ErrorActionPreference
  $ErrorActionPreference = "Continue"
  try {
    & docker @ArgsList
    return $LASTEXITCODE
  } finally {
    $ErrorActionPreference = $prev
  }
}

function Ensure-DockerReady {
  if (-not (Get-Command docker -ErrorAction SilentlyContinue)) {
    Fail "Docker is not installed. Please install Docker Desktop for Windows (https://docs.docker.com/desktop/setup/install/windows-install/) and rerun .\start.ps1."
  }
  if ((Invoke-DockerQuiet @("info")) -ne 0) {
    $desktopExe = Join-Path $env:ProgramFiles "Docker\Docker\Docker Desktop.exe"
    if (Test-Path $desktopExe) {
      Write-Step "Starting Docker Desktop..."
      Start-Process -FilePath $desktopExe | Out-Null
      $ready = $false
      for ($i = 0; $i -lt 45; $i++) {
        Start-Sleep -Seconds 2
        if ((Invoke-DockerQuiet @("info")) -eq 0) { $ready = $true; break }
      }
      if (-not $ready) {
        Fail "Docker Desktop did not become ready in time. Please open Docker Desktop, wait until it shows Running, and rerun .\start.ps1."
      }
    } else {
      Fail "Docker daemon is not running. Please start Docker Desktop and rerun .\start.ps1."
    }
  }
  if ((Invoke-DockerQuiet @("compose", "version")) -ne 0) {
    Fail "docker compose plugin is unavailable. Please update Docker Desktop and rerun .\start.ps1."
  }
}

function Read-DotEnv([string]$Path) {
  $map = @{}
  if (-not (Test-Path $Path)) { return $map }
  foreach ($line in Get-Content -Path $Path -Encoding UTF8) {
    $trimmed = $line.Trim()
    if (-not $trimmed -or $trimmed.StartsWith("#")) { continue }
    $idx = $trimmed.IndexOf("=")
    if ($idx -lt 1) { continue }
    $k = $trimmed.Substring(0, $idx).Trim()
    $v = $trimmed.Substring($idx + 1).Trim()
    if (($v.StartsWith('"') -and $v.EndsWith('"')) -or ($v.StartsWith("'") -and $v.EndsWith("'"))) {
      $v = $v.Substring(1, $v.Length - 2)
    }
    $map[$k] = $v
  }
  return $map
}

function Set-DotEnvKey([string]$Path, [string]$Key, [string]$Value) {
  $lines = @()
  if (Test-Path $Path) {
    $lines = @(Get-Content -Path $Path -Encoding UTF8)
  }
  $updated = $false
  for ($i = 0; $i -lt $lines.Count; $i++) {
    if ($lines[$i] -match "^\s*$([Regex]::Escape($Key))=") {
      $lines[$i] = "$Key=$Value"
      $updated = $true
    }
  }
  if (-not $updated) {
    $lines += "$Key=$Value"
  }
  $utf8NoBom = New-Object System.Text.UTF8Encoding($false)
  [System.IO.File]::WriteAllLines($Path, $lines, $utf8NoBom)
}

function Ensure-EnvFile([bool]$BuildFromSource = $false) {
  $envPath = Join-Path $RepoRoot ".env"
  $existing = Read-DotEnv $envPath

  if (-not $existing.ContainsKey("WEBUDDY_DB_PASSWORD") -or -not $existing["WEBUDDY_DB_PASSWORD"]) {
    Set-DotEnvKey $envPath "WEBUDDY_DB_PASSWORD" (New-RandomHex 18)
  }
  if (-not $existing.ContainsKey("WEBUDDY_DB_ROOT_PASSWORD") -or -not $existing["WEBUDDY_DB_ROOT_PASSWORD"]) {
    Set-DotEnvKey $envPath "WEBUDDY_DB_ROOT_PASSWORD" (New-RandomHex 18)
  }
  if (-not $existing.ContainsKey("AGENTFLOW_SESSION_SECRET") -or -not $existing["AGENTFLOW_SESSION_SECRET"]) {
    Set-DotEnvKey $envPath "AGENTFLOW_SESSION_SECRET" (New-RandomHex 32)
  }
  if (-not $existing.ContainsKey("WEBUDDY_DATA_DIR") -or -not $existing["WEBUDDY_DATA_DIR"]) {
    Set-DotEnvKey $envPath "WEBUDDY_DATA_DIR" "/webuddy-data"
  }
  if (-not $existing.ContainsKey("WEBUDDY_HOST_DATA_DIR") -or -not $existing["WEBUDDY_HOST_DATA_DIR"]) {
    Set-DotEnvKey $envPath "WEBUDDY_HOST_DATA_DIR" "./.webuddy-data"
  }
  if (-not $existing.ContainsKey("AGENTFLOW_HTTP_PORT") -or -not $existing["AGENTFLOW_HTTP_PORT"]) {
    $port = if ($env:AGENTFLOW_HTTP_PORT) { $env:AGENTFLOW_HTTP_PORT } else { "8090" }
    Set-DotEnvKey $envPath "AGENTFLOW_HTTP_PORT" $port
  }
  if (-not $existing.ContainsKey("WEBUDDY_MYSQL_PORT") -or -not $existing["WEBUDDY_MYSQL_PORT"]) {
    $mport = if ($env:WEBUDDY_MYSQL_PORT) { $env:WEBUDDY_MYSQL_PORT } else { "33315" }
    Set-DotEnvKey $envPath "WEBUDDY_MYSQL_PORT" $mport
  }
  if (-not $existing.ContainsKey("WEBUDDY_BIND") -or -not $existing["WEBUDDY_BIND"]) {
    Set-DotEnvKey $envPath "WEBUDDY_BIND" "0.0.0.0"
  }
  Set-DotEnvKey $envPath "COMPOSE_PATH_SEPARATOR" ";"
  if ($BuildFromSource) {
    Set-DotEnvKey $envPath "COMPOSE_FILE" "compose.yaml;compose.windows.yaml;compose.dev.yaml"
  } elseif (-not $existing.ContainsKey("COMPOSE_FILE") -or -not $existing["COMPOSE_FILE"] -or ($existing["COMPOSE_FILE"] -notmatch "compose\.windows\.yaml")) {
    Set-DotEnvKey $envPath "COMPOSE_FILE" "compose.yaml;compose.windows.yaml"
  }

  return (Read-DotEnv $envPath)
}

function Invoke-Compose {
  param([string[]]$ArgsList)
  $envPath = Join-Path $RepoRoot ".env"
  if (-not (Test-Path $envPath)) {
    Fail "Not installed yet. Run .\start.ps1 first."
  }
  $cfg = Read-DotEnv $envPath
  $env:COMPOSE_PATH_SEPARATOR = ";"
  if ($cfg.ContainsKey("COMPOSE_FILE") -and $cfg["COMPOSE_FILE"]) {
    $env:COMPOSE_FILE = $cfg["COMPOSE_FILE"]
  } else {
    $env:COMPOSE_FILE = "compose.yaml;compose.windows.yaml"
  }
  $code = Invoke-DockerLive (@("compose", "--profile", "platform") + $ArgsList)
  if ($code -ne 0) {
    Fail "docker compose $($ArgsList -join ' ') failed (exit code $code)."
  }
}

function Test-PortInUse([int]$Port) {
  try {
    $conn = Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue
    return ($null -ne $conn)
  } catch {
    return $false
  }
}

function Measure-RegistryLatencyMs([string]$Url) {
  $sw = [System.Diagnostics.Stopwatch]::StartNew()
  try {
    $req = [System.Net.HttpWebRequest]::Create($Url)
    $req.Method = "GET"
    $req.Timeout = 4000
    $req.ReadWriteTimeout = 4000
    try {
      $resp = $req.GetResponse()
      $resp.Close()
    } catch [System.Net.WebException] {
      if ($null -eq $_.Exception.Response) { return 99999 }
      $_.Exception.Response.Close()
    }
    $sw.Stop()
    return [int]$sw.ElapsedMilliseconds
  } catch {
    return 99999
  }
}

function Pull-PublishedImageWithMirror([hashtable]$Cfg, [string]$Policy = "missing") {
  $img = if ($Cfg.ContainsKey("WEBUDDY_IMAGE") -and $Cfg["WEBUDDY_IMAGE"]) {
    $Cfg["WEBUDDY_IMAGE"]
  } else {
    "ghcr.io/auntunt/webuddy-next-loopforge:2.0.0"
  }

  if ($Policy -eq "missing") {
    if ((Invoke-DockerQuiet @("image", "inspect", $img)) -eq 0) {
      Write-Host "Using existing local image: $img"
      return
    }
  }

  if (-not $img.StartsWith("ghcr.io/")) {
    Write-Step "Pulling $img ..."
    if ((Invoke-DockerLive @("pull", $img)) -ne 0) { Fail "Failed to pull $img." }
    return
  }

  $mirror = if ($env:MIRROR) { $env:MIRROR.Trim() } else { "" }
  if (-not $mirror) {
    Write-Step "Benchmarking ghcr.io vs ghcr.nju.edu.cn ..."
    $tDirect = Measure-RegistryLatencyMs "https://ghcr.io/v2/"
    $tNju    = Measure-RegistryLatencyMs "https://ghcr.nju.edu.cn/v2/"
    Write-Host ("  ghcr.io: {0}ms | ghcr.nju.edu.cn: {1}ms" -f $tDirect, $tNju)
    if ($tNju -lt $tDirect -and $tNju -lt 99999) {
      $mirror = "ghcr.nju.edu.cn"
    } else {
      $mirror = "ghcr.io"
    }
  }

  if ($mirror -ne "ghcr.io") {
    $mirroredImg = $mirror + $img.Substring("ghcr.io".Length)
    Write-Step "Pulling $mirroredImg (mirror for $img) ..."
    if ((Invoke-DockerLive @("pull", $mirroredImg)) -eq 0) {
      if ((Invoke-DockerQuiet @("tag", $mirroredImg, $img)) -eq 0) { return }
    }
    Write-Host "Mirror pull failed, falling back to $img ..." -ForegroundColor Yellow
  }

  Write-Step "Pulling $img ..."
  if ((Invoke-DockerLive @("pull", $img)) -ne 0) {
    Fail "Could not pull $img. You can retry with `$env:MIRROR='ghcr.nju.edu.cn'; .\start.ps1 or build from source with .\start.ps1 dev."
  }
}

function Invoke-MySQLPipe([string]$SqlText) {
  $psi = New-Object System.Diagnostics.ProcessStartInfo
  $psi.FileName = "docker"
  $psi.Arguments = "compose --profile platform exec -T mysql sh -c `"MYSQL_PWD=`$MYSQL_PASSWORD exec mysql --batch --skip-column-names -u webuddy webuddy`""
  $psi.WorkingDirectory = $RepoRoot
  $psi.RedirectStandardInput = $true
  $psi.RedirectStandardOutput = $true
  $psi.RedirectStandardError = $true
  $psi.UseShellExecute = $false
  $psi.CreateNoWindow = $true

  $proc = [System.Diagnostics.Process]::Start($psi)
  $utf8 = New-Object System.Text.UTF8Encoding($false)
  $writer = New-Object System.IO.StreamWriter($proc.StandardInput.BaseStream, $utf8)
  $writer.Write($SqlText)
  $writer.Flush()
  $writer.Close()
  $stdout = $proc.StandardOutput.ReadToEnd()
  $stderr = $proc.StandardError.ReadToEnd()
  $proc.WaitForExit()
  if ($proc.ExitCode -ne 0) {
    Fail "MySQL migration command failed: $stderr"
  }
  return $stdout.Trim()
}

function Apply-SchemaExtensions {
  Write-Step "Applying incremental schema migrations..."
  $obsSqlPath = Join-Path $RepoRoot "migrations\001_run_obs_generated_columns.sql"
  if (Test-Path $obsSqlPath) {
    $obsSql = Get-Content -Path $obsSqlPath -Raw -Encoding UTF8
    foreach ($pair in @(@("run_telemetry", "adapter"), @("run_logs", "level"))) {
      $tbl = $pair[0]; $col = $pair[1]
      $cnt = Invoke-MySQLPipe "SELECT COUNT(*) FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='$tbl' AND column_name='$col';`n"
      if ($cnt -eq "1") {
        Write-Host "  Already installed: $tbl.$col"
      } elseif ($cnt -eq "0") {
        $m = [Regex]::Match($obsSql, "ALTER TABLE\s+$([Regex]::Escape($tbl))\b.*?;", [System.Text.RegularExpressions.RegexOptions]::Singleline)
        if ($m.Success) {
          $null = Invoke-MySQLPipe ($m.Value + "`n")
          Write-Host "  Installed: $tbl.$col"
        }
      }
    }
  }

  $sqlFiles = @()
  foreach ($rel in @("migrations\001_webuddy_codereview.sql")) {
    $p = Join-Path $RepoRoot $rel
    if (Test-Path $p) { $sqlFiles += $p }
  }
  $seedDir = Join-Path $RepoRoot "migrations\seed"
  if (Test-Path $seedDir) {
    $sqlFiles += (Get-ChildItem -Path $seedDir -Filter "*.sql" | Sort-Object Name | ForEach-Object { $_.FullName })
  }
  foreach ($rel in @(
    "migrations\031_generic_backend_openssh.sql",
    "migrations\033_generic_sop_mr_node.sql",
    "migrations\038_generic_sop_host_credentials.sql"
  )) {
    $p = Join-Path $RepoRoot $rel
    if (Test-Path $p) { $sqlFiles += $p }
  }

  if ($sqlFiles.Count -gt 0) {
    $combined = ($sqlFiles | ForEach-Object { Get-Content -Path $_ -Raw -Encoding UTF8 }) -join "`n"
    $null = Invoke-MySQLPipe ($combined + "`n")
  }
}

function Show-AccessUrls([hashtable]$Cfg) {
  $port = if ($Cfg.ContainsKey("AGENTFLOW_HTTP_PORT") -and $Cfg["AGENTFLOW_HTTP_PORT"]) { $Cfg["AGENTFLOW_HTTP_PORT"] } else { "8090" }
  Write-Host "`n============================================================" -ForegroundColor Green
  Write-Host "  Webuddy 2.0 is running!" -ForegroundColor Green
  Write-Host "  Local URL : http://127.0.0.1:$port" -ForegroundColor Green
  try {
    $lanIp = (Get-NetIPAddress -AddressFamily IPv4 -ErrorAction SilentlyContinue |
      Where-Object { $_.IPAddress -notmatch "^(127\.|169\.254\.)" -and $_.PrefixOrigin -ne "WellKnown" } |
      Select-Object -First 1 -ExpandProperty IPAddress)
    if ($lanIp) {
      Write-Host "  LAN URL   : http://${lanIp}:$port" -ForegroundColor Green
    }
  } catch {}
  Write-Host "  MySQL     : 127.0.0.1:$($Cfg['WEBUDDY_MYSQL_PORT']) (user: webuddy)" -ForegroundColor DarkGray
  Write-Host "  Data Dir  : $($Cfg['WEBUDDY_HOST_DATA_DIR'])" -ForegroundColor DarkGray
  Write-Host "  Commands  : .\start.ps1 status | logs | stop | restart | pull | down" -ForegroundColor DarkGray
  Write-Host "============================================================`n" -ForegroundColor Green
}

function Install-Or-Start([bool]$BuildFromSource = $false) {
  Write-Step "Checking Docker Desktop & Compose..."
  Ensure-DockerReady

  Write-Step "Preparing .env and local data directories..."
  $cfg = Ensure-EnvFile -BuildFromSource:$BuildFromSource
  $hostDataDir = if ([System.IO.Path]::IsPathRooted($cfg["WEBUDDY_HOST_DATA_DIR"])) {
    $cfg["WEBUDDY_HOST_DATA_DIR"]
  } else {
    Join-Path $RepoRoot $cfg["WEBUDDY_HOST_DATA_DIR"]
  }
  foreach ($sub in @("", "home", "workspaces", "uploaded-repos", "conversations", "cli")) {
    $dir = if ($sub) { Join-Path $hostDataDir $sub } else { $hostDataDir }
    if (-not (Test-Path $dir)) { New-Item -ItemType Directory -Path $dir -Force | Out-Null }
  }

  $port = [int]$cfg["AGENTFLOW_HTTP_PORT"]
  $env:COMPOSE_PATH_SEPARATOR = ";"
  $env:COMPOSE_FILE = $cfg["COMPOSE_FILE"]
  $prevEap = $ErrorActionPreference
  $ErrorActionPreference = "Continue"
  $runningServices = @(& docker compose --profile platform ps --status running --services 2>$null)
  $ErrorActionPreference = $prevEap
  if (($runningServices -notcontains "platform") -and (Test-PortInUse $port)) {
    Fail "Port $port is already in use. Edit AGENTFLOW_HTTP_PORT in .env to a free port and rerun .\start.ps1."
  }

  if ($BuildFromSource) {
    Write-Step "Building Webuddy from local source (compose.dev.yaml)..."
    Invoke-Compose @("up", "-d", "--build", "--wait", "--wait-timeout", "300")
  } else {
    Pull-PublishedImageWithMirror -Cfg $cfg -Policy "missing"
    Write-Step "Starting MySQL and Webuddy platform containers..."
    Invoke-Compose @("up", "-d", "--no-build", "--wait", "--wait-timeout", "180")
  }

  Apply-SchemaExtensions

  Write-Step "Verifying platform health..."
  try {
    $health = Invoke-RestMethod -Uri "http://127.0.0.1:$port/api/health" -TimeoutSec 5
    Write-Host "Health check OK." -ForegroundColor Green
  } catch {
    Write-Host "Warning: /api/health did not respond immediately; check .\start.ps1 logs" -ForegroundColor Yellow
  }
  Show-AccessUrls $cfg
}

switch ($Command.ToLowerInvariant()) {
  { $_ -in @("up", "-d", "detach", "start", "install") } {
    Install-Or-Start -BuildFromSource:$false
  }
  "dev" {
    Install-Or-Start -BuildFromSource:$true
  }
  "release" {
    $envPath = Join-Path $RepoRoot ".env"
    if (Test-Path $envPath) {
      Set-DotEnvKey $envPath "COMPOSE_FILE" "compose.yaml;compose.windows.yaml"
    }
    Install-Or-Start -BuildFromSource:$false
  }
  "pull" {
    Ensure-DockerReady
    $cfg = Ensure-EnvFile -BuildFromSource:$false
    Pull-PublishedImageWithMirror -Cfg $cfg -Policy "always"
    Invoke-Compose @("pull", "--policy", "always", "mysql")
    Invoke-Compose @("up", "-d", "--no-build", "--wait", "--wait-timeout", "180")
    Apply-SchemaExtensions
    Show-AccessUrls $cfg
  }
  "status" {
    Ensure-DockerReady
    Invoke-Compose @("ps")
  }
  "logs" {
    Ensure-DockerReady
    $targets = if ($Rest -and $Rest.Count -gt 0) { $Rest } else { @("platform") }
    Invoke-Compose (@("logs", "-f") + $targets)
  }
  "stop" {
    Ensure-DockerReady
    Invoke-Compose @("stop")
  }
  "down" {
    Ensure-DockerReady
    Invoke-Compose @("down", "--remove-orphans")
  }
  "restart" {
    Ensure-DockerReady
    Invoke-Compose @("restart", "platform")
  }
  "verify" {
    $cfg = Read-DotEnv (Join-Path $RepoRoot ".env")
    $port = if ($cfg.ContainsKey("AGENTFLOW_HTTP_PORT") -and $cfg["AGENTFLOW_HTTP_PORT"]) { $cfg["AGENTFLOW_HTTP_PORT"] } else { "8090" }
    $resp = Invoke-WebRequest -Uri "http://127.0.0.1:$port/api/health" -UseBasicParsing -TimeoutSec 5
    Write-Host "HTTP $($resp.StatusCode): $($resp.Content)" -ForegroundColor Green
  }
  "uninstall" {
    Ensure-DockerReady
    $ans = Read-Host "This will stop and remove Webuddy containers AND Docker volumes (MySQL DB). Continue? [y/N]"
    if ($ans -notmatch "^[Yy]$") {
      Write-Host "Cancelled."
      exit 0
    }
    Invoke-Compose @("down", "-v", "--remove-orphans")
    Write-Host "Containers and volumes removed. Local folder .webuddy-data and .env were kept for safety; delete them manually if no longer needed." -ForegroundColor Yellow
  }
  default {
    Write-Host "Unknown command: $Command" -ForegroundColor Red
    Write-Host "Usage: .\start.ps1 [up|status|logs|stop|down|restart|pull|dev|release|verify|uninstall]"
    exit 1
  }
}
