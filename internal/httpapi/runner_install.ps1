param(
  [string]$Server = "",
  [string]$Token = "",
  [string]$Name = "",
  [int]$Concurrency = 2,
  [switch]$Service,
  [switch]$Uninstall
)

$ErrorActionPreference = "Stop"
try { [Console]::OutputEncoding = [System.Text.Encoding]::UTF8 } catch {}
try { [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12 -bor [Net.SecurityProtocolType]::Tls13 } catch {
  try { [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12 } catch {}
}
try {
  $sysProxy = [System.Net.WebRequest]::GetSystemWebProxy()
  if ($sysProxy) {
    $sysProxy.Credentials = [System.Net.CredentialCache]::DefaultNetworkCredentials
    [System.Net.WebRequest]::DefaultWebProxy = $sysProxy
  }
} catch {}

$baseDir = Join-Path $env:LOCALAPPDATA "Webuddy"
$binDir = Join-Path $baseDir "bin"
$logDir = Join-Path $baseDir "logs"
$wsDir = Join-Path $baseDir "workspaces"

if ($Uninstall) {
  Write-Host "[Webuddy] 正在停止并卸载 Windows 原生执行机..." -ForegroundColor Yellow
  Get-Process -Name "agentflow-runner" -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
  try { Unregister-ScheduledTask -TaskName "WebuddyRunner" -Confirm:$false -ErrorAction SilentlyContinue } catch {}
  Start-Sleep -Milliseconds 500
  foreach ($f in @((Join-Path $binDir "agentflow-runner.exe"), (Join-Path $binDir "agentflow-gate-mcp.exe"), (Join-Path $baseDir "start-runner.ps1"))) {
    if (Test-Path $f) { Remove-Item -Force -Path $f -ErrorAction SilentlyContinue }
  }
  Write-Host "[Webuddy] 已完成停止与卸载（工作区与日志保留在 $baseDir，如需彻底清除可手动删除该目录）。" -ForegroundColor Green
  exit 0
}

function Quote-PsSingle {
  param([string]$Value)
  if ($null -eq $Value) { return "''" }
  return "'" + ($Value -replace "'", "''") + "'"
}

if (-not $Server) {
  $Server = $env:AGENTFLOW_SERVER_URL
}
if (-not $Token) {
  $Token = $env:AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN
}
if (-not $Server) {
  Write-Host "[Webuddy] Missing -Server parameter (e.g. -Server https://webuddy.bbstack.date)" -ForegroundColor Red
  exit 1
}
$Server = $Server.TrimEnd('/')
if ($Server -notmatch '^https?://') {
  $Server = "https://$Server"
}

$archRaw = ($env:PROCESSOR_ARCHITECTURE + "").ToLower()
$arch = "amd64"
if ($archRaw -match "arm64") { $arch = "arm64" }

New-Item -ItemType Directory -Force -Path $binDir, $logDir, $wsDir | Out-Null

$runnerExe = Join-Path $binDir "agentflow-runner.exe"
$gateExe = Join-Path $binDir "agentflow-gate-mcp.exe"
$runScript = Join-Path $baseDir "start-runner.ps1"
$logFile = Join-Path $logDir "runner.log"
$errFile = Join-Path $logDir "runner.err.log"

# 1. Stop existing runner process cleanly so Windows never blocks replacing the .exe
$existing = Get-Process -Name "agentflow-runner" -ErrorAction SilentlyContinue
if ($existing) {
  Write-Host "[Webuddy] 检测到旧版执行机进程，正在停止以便更新..." -ForegroundColor Yellow
  $existing | Stop-Process -Force -ErrorAction SilentlyContinue
  Start-Sleep -Milliseconds 800
}

# 2. Download Windows native binaries
$runnerUrl = "$Server/runners/agentflow-runner?os=windows&arch=$arch"
$gateUrl = "$Server/runners/agentflow-gate-mcp?os=windows&arch=$arch"

Write-Host "[Webuddy] 正在下载 Windows ($arch) 执行机二进制..." -ForegroundColor Cyan
Invoke-WebRequest -UseBasicParsing -Uri $runnerUrl -OutFile $runnerExe
Write-Host "[Webuddy] 正在下载 Gate MCP 辅助程序..." -ForegroundColor Cyan
try {
  Invoke-WebRequest -UseBasicParsing -Uri $gateUrl -OutFile $gateExe
} catch {
  Write-Host "[Webuddy] Gate MCP 下载跳过（可选）：$($_.Exception.Message)" -ForegroundColor Yellow
}

# Unblock downloaded executables (avoid SmartScreen/Zone.Identifier prompts)
try { Unblock-File -Path $runnerExe -ErrorAction SilentlyContinue } catch {}
try { if (Test-Path $gateExe) { Unblock-File -Path $gateExe -ErrorAction SilentlyContinue } } catch {}

# 3. Add binDir to User PATH idempotently
$userPath = [Environment]::GetEnvironmentVariable("Path", "User")
if (-not $userPath) { $userPath = "" }
if ($userPath -notlike "*$binDir*") {
  $newPath = if ($userPath) { "$userPath;$binDir" } else { $binDir }
  [Environment]::SetEnvironmentVariable("Path", $newPath, "User")
  $env:Path = "$env:Path;$binDir"
}

# 4. Write launcher script safely with PowerShell single-quote escaping.
#    Never persist the one-time bootstrap -token to disk: pass it only via
#    process environment on initial launch so durable credentials live in state.json.
$persistedArgs = @("-server", $Server, "-concurrency", "$Concurrency", "-workspace", $wsDir)
if ($Name) { $persistedArgs += @("-name", $Name) }
$quotedArgs = ($persistedArgs | ForEach-Object { Quote-PsSingle $_ }) -join " "

$launcherLines = @(
  '$ErrorActionPreference = ''Stop'''
  ('$env:AGENTFLOW_GATE_MCP_BINARY = ' + (Quote-PsSingle $gateExe))
  ('$env:AGENTFLOW_SERVER_URL = ' + (Quote-PsSingle $Server))
  ('& ' + (Quote-PsSingle $runnerExe) + ' ' + $quotedArgs + ' >> ' + (Quote-PsSingle $logFile) + ' 2>> ' + (Quote-PsSingle $errFile))
)
$launcherLines | Set-Content -Path $runScript -Encoding UTF8

# 5. Start as background service or foreground
if ($Service) {
  $taskName = "WebuddyRunner"
  try {
    $action = New-ScheduledTaskAction -Execute "powershell.exe" -Argument "-NoProfile -WindowStyle Hidden -ExecutionPolicy Bypass -File `"$runScript`""
    $trigger = New-ScheduledTaskTrigger -AtLogOn
    $settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries -RestartCount 3 -RestartInterval (New-TimeSpan -Minutes 1)
    Register-ScheduledTask -TaskName $taskName -Action $action -Trigger $trigger -Settings $settings -Force | Out-Null
    Write-Host "[Webuddy] 已注册开机自启计划任务：$taskName" -ForegroundColor Green
  } catch {
    Write-Host "[Webuddy] 计划任务注册跳过（将以普通后台进程启动）：$($_.Exception.Message)" -ForegroundColor Yellow
  }
  $prevTokenEnv = $env:AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN
  try {
    if ($Token) { $env:AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN = $Token }
    Start-Process -FilePath "powershell.exe" -ArgumentList "-NoProfile -WindowStyle Hidden -ExecutionPolicy Bypass -File `"$runScript`"" -WindowStyle Hidden
    Start-Sleep -Seconds 2
  } finally {
    $env:AGENTFLOW_RUNNER_BOOTSTRAP_TOKEN = $prevTokenEnv
  }
  $proc = Get-Process -Name "agentflow-runner" -ErrorAction SilentlyContinue
  if ($proc) {
    Write-Host "[Webuddy] Windows 原生执行机已启动并连接平台！(PID: $($proc.Id))" -ForegroundColor Green
    Write-Host "[Webuddy] 日志路径：$logFile" -ForegroundColor Gray
    Write-Host "[Webuddy] 卸载/停止命令：Stop-Process -Name agentflow-runner -Force; Unregister-ScheduledTask -TaskName WebuddyRunner -Confirm:`$false" -ForegroundColor Gray
  } else {
    Write-Host "[Webuddy] 启动未检测到常驻进程，请查看错误日志：$errFile" -ForegroundColor Yellow
    if (Test-Path $errFile) { Get-Content $errFile -Tail 20 }
  }
} else {
  $fgArgs = @($persistedArgs)
  if ($Token) { $fgArgs += @("-token", $Token) }
  Write-Host "[Webuddy] 正在前台启动 Windows 原生执行机（按 Ctrl+C 退出）..." -ForegroundColor Green
  $env:AGENTFLOW_GATE_MCP_BINARY = $gateExe
  & $runnerExe @fgArgs
}
