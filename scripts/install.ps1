param(
  [string]$Server = $env:AGENTLOG_SERVER,
  [string]$Code = $env:AGENTLOG_CODE,
  [string]$Version = 'latest',
  [switch]$AllowInsecure, [switch]$NoBackfill, [switch]$NoTimer
)
$ErrorActionPreference = 'Stop'
$DefaultServerUrl = "__AGENTLOG_DEFAULT_SERVER__"
if (-not $Server -and $DefaultServerUrl -ne ('__AGENTLOG_DEFAULT_' + 'SERVER__')) { $Server = $DefaultServerUrl }
if ($Code -and ($Code -notmatch '^\d{6}$' -or -not $Server)) { throw 'A six-digit code and server URL are required.' }
if ($Version -eq 'latest') { $endpoint = 'latest' } elseif ($Version -match '^v[0-9][a-zA-Z0-9._-]*$') { $endpoint = "tags/$Version" } else { throw 'Version must be latest or a v-prefixed tag.' }
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64' -or $env:PROCESSOR_ARCHITEW6432 -eq 'ARM64') { 'arm64' } elseif ([Environment]::Is64BitOperatingSystem) { 'amd64' } else { throw 'Unsupported architecture.' }
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
$tmp = Join-Path ([IO.Path]::GetTempPath()) ('agentlog-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
  $release = Invoke-RestMethod -Uri "https://api.github.com/repos/Cybecho/agentlog/releases/$endpoint" -Headers @{ 'User-Agent' = 'AgentLog-installer' }
  $tag = $release.tag_name
  if ($tag -notmatch '^v[0-9][a-zA-Z0-9._-]*$' -or ($Version -ne 'latest' -and $tag -ne $Version)) { throw 'Invalid release tag.' }
  $archive = "agentlog_$($tag.Substring(1))_windows_$arch.zip"
  $base = "https://github.com/Cybecho/agentlog/releases/download/$tag"
  $zip = Join-Path $tmp $archive
  Invoke-WebRequest -Uri "$base/$archive" -OutFile $zip -UseBasicParsing
  $checksums = Join-Path $tmp 'checksums.txt'
  Invoke-WebRequest -Uri "$base/checksums.txt" -OutFile $checksums -UseBasicParsing
  $lines = @(Get-Content $checksums | Where-Object { $_ -match ('^([a-fA-F0-9]{64})\s+\*?' + [regex]::Escape($archive) + '$') })
  if ($lines.Count -ne 1) { throw 'Missing or ambiguous checksum.' }
  $expected = ($lines[0] -split '\s+')[0]
  if ((Get-FileHash -Algorithm SHA256 $zip).Hash -ne $expected) { throw 'Checksum mismatch.' }
  Expand-Archive -Path $zip -DestinationPath (Join-Path $tmp 'unpacked')
  $dir = Join-Path $env:LOCALAPPDATA 'agentlog'
  New-Item -ItemType Directory -Force -Path $dir | Out-Null
  $bin = Join-Path $dir 'agentlog.exe'
  Copy-Item (Join-Path $tmp 'unpacked\agentlog.exe') $bin -Force
  $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
  if (@($userPath -split ';' | Where-Object { $_.TrimEnd('\') -ieq $dir.TrimEnd('\') }).Count -eq 0) { [Environment]::SetEnvironmentVariable('Path', (($userPath.TrimEnd(';') + ';' + $dir).TrimStart(';')), 'User') }
  if ($Code) {
    $pairArgs = @('pair', $Server, $Code); if ($AllowInsecure) { $pairArgs += '--allow-insecure' }
    & $bin @pairArgs; if ($LASTEXITCODE -ne 0) { throw 'Pairing failed.' }
    if (-not $NoBackfill) { & $bin scan --once --full; if ($LASTEXITCODE -ne 0) { throw 'Backfill failed.' } } else { & $bin doctor; if ($LASTEXITCODE -ne 0) { throw 'Doctor failed.' } }
    if (-not $NoTimer) {
      $action = New-ScheduledTaskAction -Execute $bin -Argument 'scan --once'
      $trigger = New-ScheduledTaskTrigger -Once -At (Get-Date).AddMinutes(1) -RepetitionInterval (New-TimeSpan -Minutes 5)
      Register-ScheduledTask -TaskName 'AgentLogScan' -Action $action -Trigger $trigger -Force | Out-Null
    }
  }
  Write-Host "Installed $bin"
} finally { Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue }
