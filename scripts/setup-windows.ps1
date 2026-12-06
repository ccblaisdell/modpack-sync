param(
  [Parameter(Mandatory)] [string]$User,      # Windows account that plays, e.g. sam
  [Parameter(Mandatory)] [string]$HostLabel  # name shown in pack revisions, e.g. den-pc
)
# Run as an administrator. Idempotent: safe to re-run.
$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

function Step($m) { Write-Output "== $m" }
function Fetch($url, $out) { Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $out }

$profileDir = (Get-CimInstance Win32_UserProfile | Where-Object { $_.LocalPath -match "\\$([regex]::Escape($User))$" }).LocalPath
if (-not $profileDir) { throw "no profile for user $User" }
$local   = Join-Path $profileDir "AppData\Local"
$roaming = Join-Path $profileDir "AppData\Roaming"
Step "profile $profileDir"

# --- Python (all users) -------------------------------------------------------
$py = "C:\Program Files\Python315\python.exe"
if (-not (Test-Path $py)) {
  Step "installing Python 3.15.2"
  $exe = "$env:TEMP\python-3.15.2-amd64.exe"
  Fetch "https://www.python.org/ftp/python/3.15.2/python-3.15.2-amd64.exe" $exe
  $p = Start-Process $exe -Wait -PassThru -ArgumentList "/quiet","InstallAllUsers=1","PrependPath=1","Include_test=0","Include_launcher=1","Shortcuts=0"
  Remove-Item $exe
  if ($p.ExitCode -ne 0) { throw "python installer exit $($p.ExitCode)" }
}
$pyw = "C:\Program Files\Python315\pythonw.exe"
Step ("python: " + (& $py --version))

# --- VC++ runtime (Prism MSVC build needs it) ---------------------------------
if (-not (Test-Path "C:\Windows\System32\vcruntime140_1.dll")) {
  Step "installing VC++ runtime"
  $exe = "$env:TEMP\vc_redist.x64.exe"
  Fetch "https://aka.ms/vs/17/release/vc_redist.x64.exe" $exe
  Start-Process $exe -Wait -ArgumentList "/install","/quiet","/norestart" | Out-Null
  Remove-Item $exe
}

# --- Prism Launcher (shared program, per-user data in %APPDATA%) ---------------
$prismExe = "C:\Program Files\PrismLauncher\prismlauncher.exe"
if (-not (Test-Path $prismExe)) {
  Step "installing Prism Launcher 12.0.0"
  $zip = "$env:TEMP\prism.zip"
  Fetch "https://github.com/PrismLauncher/PrismLauncher/releases/download/12.0.0/PrismLauncher-Windows-MSVC-Portable-12.0.0.zip" $zip
  $tmp = "$env:TEMP\prism"; Expand-Archive -Force $zip $tmp
  $src = (Get-ChildItem -Recurse -Filter prismlauncher.exe $tmp | Select-Object -First 1).DirectoryName
  New-Item -ItemType Directory -Force "C:\Program Files\PrismLauncher" | Out-Null
  Copy-Item "$src\*" "C:\Program Files\PrismLauncher" -Recurse -Force
  Remove-Item -Recurse -Force $zip, $tmp
  # Without portable.txt Prism keeps its data in each user's %APPDATA%\PrismLauncher.
  Remove-Item -Force -ErrorAction SilentlyContinue "C:\Program Files\PrismLauncher\portable.txt"
  $ws = New-Object -ComObject WScript.Shell
  $lnk = $ws.CreateShortcut("C:\ProgramData\Microsoft\Windows\Start Menu\Programs\Prism Launcher.lnk")
  $lnk.TargetPath = $prismExe; $lnk.WorkingDirectory = "C:\Program Files\PrismLauncher"; $lnk.Save()
}
Step "prism: $prismExe"

# --- Syncthing (shared program, per-user config) -------------------------------
$st = "C:\Program Files\Syncthing\syncthing.exe"
if (-not (Test-Path $st)) {
  Step "installing Syncthing 2.1.7"
  $zip = "$env:TEMP\st.zip"
  Fetch "https://github.com/syncthing/syncthing/releases/download/v2.1.7/syncthing-windows-amd64-v2.1.7.zip" $zip
  Expand-Archive -Force $zip "$env:TEMP\st"
  New-Item -ItemType Directory -Force "C:\Program Files\Syncthing" | Out-Null
  Copy-Item "$env:TEMP\st\syncthing-windows-amd64-v2.1.7\*" "C:\Program Files\Syncthing" -Recurse -Force
  Remove-Item -Recurse -Force $zip, "$env:TEMP\st"
}
if (-not (Get-NetFirewallRule -DisplayName "Syncthing" -ErrorAction SilentlyContinue)) {
  New-NetFirewallRule -DisplayName "Syncthing" -Program $st -Direction Inbound -Action Allow -Profile Any | Out-Null
}
# modpack-sync serves files to other PCs on the network (peer.py); default peer_port 47621.
if (-not (Get-NetFirewallRule -DisplayName "modpack-sync" -ErrorAction SilentlyContinue)) {
  New-NetFirewallRule -DisplayName "modpack-sync" -Program $pyw -Direction Inbound -Action Allow -Profile Any -Protocol TCP -LocalPort 47621 | Out-Null
}
$stHome = Join-Path $local "Syncthing"
if (-not (Test-Path (Join-Path $stHome "config.xml"))) {
  & $st generate --home $stHome 2>&1 | Out-Null
}
$deviceId = (& $st device-id --home $stHome).Trim()
Step "syncthing device: $deviceId"

# --- modpack-sync app + config ----------------------------------------------
$app = Join-Path $local "modpack-sync-app"
# A running modpack-sync keeps the app folder in use; stop it before replacing the code.
Stop-ScheduledTask -TaskName "modpack-sync ($User)" -ErrorAction SilentlyContinue
Get-CimInstance Win32_Process -Filter "Name='pythonw.exe' OR Name='python.exe'" |
  Where-Object { $_.CommandLine -like "*modpack_sync*" -or $_.CommandLine -like "*$app*" } |
  Where-Object { (Invoke-CimMethod -InputObject $_ -MethodName GetOwner).User -eq $User } |
  Invoke-CimMethod -MethodName Terminate | Out-Null
Start-Sleep -Seconds 2
Step "downloading modpack-sync (main)"
$zip = "$env:TEMP\msync.zip"
Fetch "https://codeload.github.com/ccblaisdell/modpack-sync/zip/refs/heads/main" $zip
$tmp = "$env:TEMP\msync"; if (Test-Path $tmp) { Remove-Item -Recurse -Force $tmp }
Expand-Archive -Force $zip $tmp
if (Test-Path $app) { Remove-Item -Recurse -Force $app }
Move-Item (Join-Path $tmp "modpack-sync-main") $app
Remove-Item -Recurse -Force $zip, $tmp
# Move-Item keeps the admin temp dir's permissions; inherit the user's profile ACL instead.
icacls $app /reset /T /Q | Out-Null

$dataDir = Join-Path $local "modpack-sync"
# .stfolder is Syncthing's marker; without it Syncthing refuses to sync the folder
# (a safety check against syncing an unmounted or deleted folder).
New-Item -ItemType Directory -Force $dataDir, (Join-Path $profileDir "ModpackSync\.stfolder") | Out-Null
$cfg = Join-Path $dataDir "config.toml"
@"
# modpack-sync settings for this PC. See README.md.
sync_dir = '$profileDir\ModpackSync'
host = "$HostLabel"
poll_seconds = 60
install_own_packs = false
prism_dir = '$roaming\PrismLauncher'
"@ | ForEach-Object { [IO.File]::WriteAllText($cfg, $_, (New-Object Text.UTF8Encoding $false)) }
Step "config written: $cfg"

# --- Logon tasks, running as the user, no windows ----------------------------
$principal = New-ScheduledTaskPrincipal -UserId "$env:COMPUTERNAME\$User" -LogonType Interactive -RunLevel Limited
$trigger = New-ScheduledTaskTrigger -AtLogOn -User "$env:COMPUTERNAME\$User"
$settings = New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries `
  -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -MultipleInstances IgnoreNew
$tasks = @{
  "Syncthing ($User)"     = New-ScheduledTaskAction -Execute $st -Argument "serve --no-browser --no-restart --no-console --home `"$stHome`""
  "modpack-sync ($User)"  = New-ScheduledTaskAction -Execute $pyw -Argument "-m modpack_sync run" -WorkingDirectory $app
}
$loggedOn = @(Get-Process explorer -IncludeUserName -ErrorAction SilentlyContinue | Where-Object { $_.UserName -like "*\$User" }).Count -gt 0
foreach ($name in $tasks.Keys) {
  Register-ScheduledTask -TaskName $name -Action $tasks[$name] -Principal $principal -Trigger $trigger -Settings $settings -Force | Out-Null
  if ($loggedOn) { Start-ScheduledTask -TaskName $name }
  Step "task '$name' registered$(if ($loggedOn) { ' and started' } else { ' (starts when ' + $User + ' signs in)' })"
}
