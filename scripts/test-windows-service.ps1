# The Windows service on a real Windows machine (CI's windows-latest runner,
# run as administrator; it changes the machine, so never run it on yours):
# install/neodesk.ps1 -Auto installs the binary given with -Binary as the
# service NeoDeskServer, then the checks below run against the service
# manager. Then an install made the old way (a scheduled task under SYSTEM
# with its launcher) is updated and becomes the service, folders that belong
# to another account stop an install until they are taken over, an update
# takes away rights somebody else has, and the uninstall removes it all.
#
#   powershell -NoProfile -ExecutionPolicy Bypass -File scripts\test-windows-service.ps1 -Binary <neodesk-server.exe>
param([Parameter(Mandatory = $true)][string]$Binary)
$ErrorActionPreference = 'Stop'

$root = Split-Path -Parent $PSScriptRoot
$installer = Join-Path $root 'install\neodesk.ps1'
$name = 'NeoDeskServer'
$serverDir = 'C:\NeoDesk'
$exe = Join-Path $serverDir 'neodesk-server.exe'
$log = Join-Path $serverDir 'logs\server.log'
$consoleDir = 'C:\NeoDeskConsole'
$folders = @($serverDir, $consoleDir, 'C:\NeoDesk-Backups')
$script:failures = 0
function Fail([string]$Message) { Write-Host "FAIL: $Message" -ForegroundColor Red; $script:failures++ }
function Step([string]$Message) { Write-Host ""; Write-Host "== $Message" -ForegroundColor Cyan }

function Invoke-Installer([string[]]$Arguments) {
    $env:RELAY_SERVERS = '127.0.0.1'
    & powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File $installer @Arguments | Out-Host
    return $LASTEXITCODE
}

# The script's menu in Windows PowerShell with these answers, one a line:
# what it writes. The zeros after them leave every menu.
function Invoke-Menu([string[]]$Answers) {
    $file = Join-Path $env:TEMP 'neodesk-answers.txt'
    [IO.File]::WriteAllText($file, ((@($Answers) + @('0') * 20) -join "`r`n"))
    $out = (& cmd.exe /c "powershell.exe -NoProfile -ExecutionPolicy Bypass -File `"$installer`" < `"$file`"") -join "`n"
    Remove-Item $file
    Write-Host $out
    return $out
}

function Get-ServiceConfig { Get-CimInstance -ClassName Win32_Service -Filter "Name='$name'" }

function Wait-Until([scriptblock]$Condition, [int]$Seconds) {
    $deadline = (Get-Date).AddSeconds($Seconds)
    do {
        if (& $Condition) { return $true }
        Start-Sleep -Seconds 1
    } while ((Get-Date) -lt $deadline)
    return $false
}

function Test-ServerAnswers {
    & $exe check --api http://127.0.0.1:21114/api/health --port 127.0.0.1:21116 --port 127.0.0.1:21117 | Out-Null
    return ($LASTEXITCODE -eq 0)
}

function Get-ServerProcessId {
    $svc = Get-ServiceConfig
    if ($svc -and $svc.ProcessId) { return [int]$svc.ProcessId }
    return 0
}

# Back up now in the console, which runs under the service's own account:
# complete, so that account can read all that a backup holds and no update
# stops at it
function Test-BackupNow([string]$When) {
    $word = 'Aa1!' + [guid]::NewGuid().ToString('N')
    # From a file: a pipe of PowerShell 5.1 starts with a byte order mark
    # when the console is in UTF-8
    $file = Join-Path $env:TEMP 'neodesk-password.txt'
    [IO.File]::WriteAllText($file, "$word`n")
    $env:NEODESK_ENV_FILE = 'C:\NeoDeskConsole\.env'
    & cmd.exe /c "`"$exe`" reset-password --existing admin < `"$file`"" | Out-Null
    if ($LASTEXITCODE -ne 0) { Fail "$When the password could not be set" }
    $env:NEODESK_ENV_FILE = $null
    Remove-Item $file
    $console = @('https://127.0.0.1:5443', 'http://127.0.0.1:3375') | Where-Object { & curl.exe -ksf -o NUL --max-time 5 "$_/health"; $LASTEXITCODE -eq 0 } | Select-Object -First 1
    $jar = Join-Path $env:TEMP 'neodesk-cookies.txt'
    $body = Join-Path $env:TEMP 'neodesk-login.json'
    Remove-Item $jar -ErrorAction SilentlyContinue
    & curl.exe -ksf -c $jar -b $jar -o NUL "$console/api/auth/login-page"
    $csrf = ''
    if ((Get-Content $jar -Raw) -match "\t__csrf\S*\t(\S+)") { $csrf = ($Matches[1] -split '%7C|\|')[0] }
    [IO.File]::WriteAllText($body, (@{ username = 'admin'; password = $word } | ConvertTo-Json -Compress))
    $answer = (& curl.exe -ks -c $jar -b $jar -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' --data "@$body" "$console/api/auth/login") -join ''
    if ($answer -notlike '*"success":true*') { Fail "$When the admin could not sign in at ${console}: $answer" }
    [IO.File]::WriteAllText($body, '{}')
    $answer = (& curl.exe -ks -c $jar -b $jar -H "X-CSRF-Token: $csrf" -H 'Content-Type: application/json' --data "@$body" "$console/api/settings/backup/schedule/run") -join ''
    Remove-Item $jar, $body -ErrorAction SilentlyContinue
    if ($answer -notlike '*"success":true*') { Fail "$When the backup is not complete: $answer" }
}

function Get-LogText { if (Test-Path $log) { Get-Content $log -Raw } else { '' } }

# What in the install's folders belongs to somebody other than
# Administrators, SYSTEM and the service, or gives somebody else a right
function Get-ExtraRights {
    $sid = [Security.Principal.SecurityIdentifier]
    $ours = @('S-1-5-32-544', 'S-1-5-18', [regex]::Match(((& sc.exe showsid $name) -join ' '), 'S-1-5-80-[\d-]+').Value)
    foreach ($folder in $folders) {
        if (-not (Test-Path $folder)) { "$folder is not there"; continue }
        foreach ($item in @(Get-Item -LiteralPath $folder -Force) + @(Get-ChildItem -LiteralPath $folder -Recurse -Force)) {
            $acl = Get-Acl -LiteralPath $item.FullName
            foreach ($who in @($acl.GetOwner($sid).Value) + @($acl.GetAccessRules($true, $true, $sid) | ForEach-Object { $_.IdentityReference.Value })) {
                if ($ours -notcontains $who) { "$($item.FullName): $who" }
            }
        }
    }
}

# The settings and the key an install must not lose
function Get-KeptData { return "$(@(Get-Content (Join-Path $consoleDir '.env') | Where-Object { $_ -like 'SESSION_SECRET=*' }) -join '') $((Get-FileHash (Join-Path $serverDir 'id_ed25519')).Hash)" }

# A task of the server's name that runs as another account, with a folder of
# something else: the install goes to its own folder and leaves that alone
$elsewhere = 'C:\nd-elsewhere'
New-Item -ItemType Directory -Path $elsewhere | Out-Null
Set-Content -Path (Join-Path $elsewhere 'something.txt') -Value 'x'
$elsewhereRights = (Get-Acl $elsewhere).Sddl
$action = New-ScheduledTaskAction -Execute 'cmd.exe' -Argument "/c `"$elsewhere\start-neodesk-server.cmd`""
Register-ScheduledTask -TaskName $name -Action $action -Trigger (New-ScheduledTaskTrigger -Once -At (Get-Date).AddDays(1)) | Out-Null

Step 'Install with -Auto'
# The binary is built from this checkout. On a release commit it carries the
# release's version without being the release's file, which the installer
# refuses unless -SkipVerify is given.
$code = Invoke-Installer @('-Auto', '-Binary', $Binary, '-SkipVerify')
if ($code -ne 0) { Fail "the install ended with $code" }
if ((Get-Acl $elsewhere).Sddl -ne $elsewhereRights) { Fail "the install changed the rights of $elsewhere" }

Step 'Only Administrators, SYSTEM and the service get into the folders'
$extra = @(Get-ExtraRights)
if ($extra.Count) { Fail "others have rights in the folders: $($extra[0..4] -join ' | ')" }

Step 'The service as the service manager has it'
$svc = Get-ServiceConfig
if (-not $svc) { Fail 'no service NeoDeskServer'; exit 1 }
if ($svc.PathName -notlike "`"$exe`" -mode all *") { Fail "the service runs $($svc.PathName)" }
if ($svc.StartName -ne "NT SERVICE\$name") { Fail "the service runs as $($svc.StartName)" }
if ($svc.StartMode -ne 'Auto') { Fail "the service starts $($svc.StartMode)" }
if ($svc.DisplayName -ne 'NeoDesk Server') { Fail "the display name is $($svc.DisplayName)" }
if (Get-ScheduledTask -TaskName $name -ErrorAction SilentlyContinue) { Fail 'the install registered a scheduled task' }
$environment = (Get-ItemProperty -Path "HKLM:\SYSTEM\CurrentControlSet\Services\$name" -Name Environment).Environment
if ($environment -notcontains 'NEODESK_SUPERVISOR=windows-service') { Fail "the service's environment: $($environment -join ' ')" }
$failure = (& sc.exe qfailure $name) -join "`n"
if ($failure -notmatch 'RESTART') { Fail "no restart after a failure: $failure" }
$flag = (& sc.exe qfailureflag $name) -join "`n"
if ($flag -notmatch 'TRUE') { Fail "an exit with an error status does not count as a failure: $flag" }

Step 'It runs under its own account and answers'
if (-not (Wait-Until { (Get-Service $name).Status -eq 'Running' -and (Test-ServerAnswers) } 90)) { Fail 'the service does not answer' }
$owner = Invoke-CimMethod -InputObject (Get-CimInstance Win32_Process -Filter "ProcessId=$(Get-ServerProcessId)") -MethodName GetOwner
if ("$($owner.Domain)\$($owner.User)" -ne "NT SERVICE\$name") { Fail "the server process runs as $($owner.Domain)\$($owner.User)" }
if ((Get-LogText) -notmatch 'NeoDesk Server') { Fail "the server writes no log to $log" }
$acl = (& icacls (Join-Path $serverDir '.api_key')) -join "`n"
if ($acl -notmatch "NT SERVICE\\$name" -or $acl -match 'BUILTIN\\Users') { Fail "the API key's ACL: $acl" }
Test-BackupNow 'after the install'

Step 'Validation and diagnostics find nothing wrong with it'
$out = Invoke-Menu @('4', '', '8', '0')
if ($out -notmatch 'INSTALLATION VALIDATION' -or $out -notmatch 'API Connectivity') { Fail 'the menu did not get to the validation and the diagnostics' }
foreach ($word in 'CONFLICT', 'Not listening', 'rule\(s\) missing', 'Found \d+ ', 'UNREACHABLE') { if ($out -match $word) { Fail "validation or diagnostics of a healthy install say $($Matches[0])" } }

Step 'The dashes of the .env template come through the install and the menu'
function Test-EnvText([string]$When) {
    $file = Join-Path $consoleDir '.env'
    $text = [IO.File]::ReadAllText($file, (New-Object Text.UTF8Encoding($false, $true)))
    if (-not $text.Contains("sessions $([char]0x2014) passwords")) { Fail "$When .env has lost the dash of its template" }
    if ([IO.File]::ReadAllBytes($file)[0] -eq 0xEF) { Fail "$When .env starts with a byte order mark" }
}
Test-EnvText 'after the install'
Invoke-Menu @('2', '2', 'main') | Out-Null
if (-not (@(Get-Content (Join-Path $consoleDir '.env')) -contains 'UPDATE_GITHUB_BRANCH=main')) { Fail 'the menu did not save the update channel' }
Test-EnvText 'after the change of the update channel'

Step 'A new self-signed certificate from the menu'
$crt = Join-Path $serverDir 'ssl\neodesk.crt'
$before = (Get-FileHash $crt).Hash
$out = Invoke-Menu @('C', '3', 'desk.example.org', 'y', '')
if ((Get-FileHash $crt).Hash -eq $before) { Fail 'the menu made no new certificate' }
if (-not (@(Get-Content (Join-Path $consoleDir '.env')) -contains "SSL_CERT_PATH=$crt")) { Fail 'the menu did not give the console the new certificate' }
if (-not (Wait-Until { & curl.exe -ksf -o NUL --max-time 5 https://127.0.0.1:5443/health; ($LASTEXITCODE -eq 0) -and (Test-ServerAnswers) } 90)) { Fail 'the server does not answer with the new certificate' }
Test-EnvText 'after the new certificate'
$extra = @(Get-ExtraRights)
if ($extra.Count) { Fail "after the new certificate others have rights in the folders: $($extra[0..4] -join ' | ')" }

Step 'A stop of the service stops the server cleanly and it stays stopped'
$before = (Get-LogText).Length
Stop-Service -Name $name
$after = (Get-LogText).Substring($before)
foreach ($line in 'Service stop requested, shutting down', 'Server stopped', "Windows service $name stopped (exit status 0)") {
    if (-not $after.Contains($line)) { Fail "the log of the stop has no '$line': $after" }
}
Start-Sleep -Seconds 8
if ((Get-Service $name).Status -ne 'Stopped') { Fail "after a stop the service is $((Get-Service $name).Status): a clean stop counted as a failure" }

Step 'A crash is followed by a new start'
Start-Service -Name $name
if (-not (Wait-Until { Test-ServerAnswers } 90)) { Fail 'the service does not answer after its start' }
$pid1 = Get-ServerProcessId
Stop-Process -Id $pid1 -Force
if (-not (Wait-Until { $p = Get-ServerProcessId; $p -ne 0 -and $p -ne $pid1 -and (Test-ServerAnswers) } 60)) { Fail 'the service manager did not start the server again after it was ended' }

Step 'An install made the old way, a scheduled task under SYSTEM, becomes the service at its update'
$serverArgs = ($svc.PathName -replace '^"[^"]*"\s*', '')
Stop-Service -Name $name
& sc.exe delete $name | Out-Null
$launcher = Join-Path $serverDir 'start-neodesk-server.cmd'
$lines = @('@echo off')
foreach ($pair in $environment) { if ($pair -notlike 'NEODESK_SUPERVISOR=*') { $lines += "set `"$pair`"" } }
$lines += @('set "NEODESK_SUPERVISOR=task"', ':run', "`"$exe`" $serverArgs >> `"$log`" 2>&1", 'timeout /t 2 /nobreak >nul', 'goto run')
Set-Content -Path $launcher -Value $lines -Encoding ASCII
$action = New-ScheduledTaskAction -Execute 'cmd.exe' -Argument "/c `"$launcher`"" -WorkingDirectory $serverDir
$principal = New-ScheduledTaskPrincipal -UserId 'SYSTEM' -LogonType ServiceAccount -RunLevel Highest
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero)
Register-ScheduledTask -TaskName $name -Action $action -Trigger (New-ScheduledTaskTrigger -AtStartup) -Principal $principal -Settings $settings | Out-Null
Start-ScheduledTask -TaskName $name
if (-not (Wait-Until { Test-ServerAnswers } 90)) { Fail 'the old-style task install does not answer' }
$code = Invoke-Installer @('-Update', '-Binary', $Binary, '-SkipVerify')
if ($code -ne 0) { Fail "the update ended with $code" }
if (Get-ScheduledTask -TaskName $name -ErrorAction SilentlyContinue) { Fail 'the task stays after the update' }
if (Test-Path $launcher) { Fail 'the launcher stays after the update' }
$svc = Get-ServiceConfig
if (-not $svc -or $svc.StartName -ne "NT SERVICE\$name") { Fail "after the update the server is not the service under its account: $($svc.StartName)" }
elseif (($svc.PathName -replace '^"[^"]*"\s*', '') -ne $serverArgs) { Fail "the service lost the task's arguments: $($svc.PathName)" }
if (-not (Wait-Until { (Get-Service $name).Status -eq 'Running' -and (Test-ServerAnswers) } 90)) { Fail 'the service does not answer after the update' }
if (@(Get-Process -Name 'neodesk-server' -ErrorAction SilentlyContinue).Count -ne 1) { Fail 'more than one server runs after the update' }
Test-BackupNow 'after the update'

Step 'Kept data in folders of another account: the install stops, and goes on with -TakeOverFolders'
$other = 'neodesk-test'
New-LocalUser -Name $other -NoPassword | Out-Null
$kept = Get-KeptData
$code = Invoke-Installer @('-Uninstall', '-Auto')
if (Get-Service -Name $name -ErrorAction SilentlyContinue) { Fail 'the service stays after the uninstall that keeps the data' }
Copy-Item -Path "$env:windir\System32\whoami.exe" -Destination (Join-Path $serverDir 'helper.exe')
foreach ($folder in $folders) {
    & icacls.exe $folder /grant "${other}:(OI)(CI)F" /Q | Out-Null
    & icacls.exe $folder /setowner $other /T /C /Q | Out-Null
}
$code = Invoke-Installer @('-Auto', '-Binary', $Binary, '-SkipVerify')
if ($code -eq 0) { Fail 'the install went into folders of another account' }
if (Get-Service -Name $name -ErrorAction SilentlyContinue) { Fail 'the install that stopped made the service' }
if ((Get-Acl $serverDir).Owner -notlike "*\$other") { Fail "the install that stopped changed the folder's owner to $((Get-Acl $serverDir).Owner)" }
$code = Invoke-Installer @('-Auto', '-Binary', $Binary, '-SkipVerify', '-TakeOverFolders')
if ($code -ne 0) { Fail "the install with -TakeOverFolders ended with $code" }
$extra = @(Get-ExtraRights)
if ($extra.Count) { Fail "after -TakeOverFolders others have rights in the folders: $($extra[0..4] -join ' | ')" }
if ((Get-KeptData) -ne $kept) { Fail 'the settings or the key are not the ones from before' }
if (Test-Path (Join-Path $serverDir 'helper.exe')) { Fail 'a program of the other account stays under its name' }
if (-not (Wait-Until { (Get-Service $name).Status -eq 'Running' -and (Test-ServerAnswers) } 90)) { Fail 'the service does not answer after -TakeOverFolders' }

Step 'An update takes away the rights of others and keeps the data'
foreach ($folder in $folders) { & icacls.exe $folder /grant "${other}:(OI)(CI)M" /Q | Out-Null }
Copy-Item -Path "$env:windir\System32\whoami.exe" -Destination (Join-Path $serverDir 'helper.exe')
$code = Invoke-Installer @('-Update', '-Binary', $Binary, '-SkipVerify')
if ($code -ne 0) { Fail "the update of an install with extra rights ended with $code" }
$extra = @(Get-ExtraRights)
if ($extra.Count) { Fail "after the update others have rights in the folders: $($extra[0..4] -join ' | ')" }
if ((Get-KeptData) -ne $kept) { Fail 'the update changed the settings or the key' }
if (Test-Path (Join-Path $serverDir 'helper.exe')) { Fail 'the update left a program others could change under its name' }
if (-not (Wait-Until { (Get-Service $name).Status -eq 'Running' -and (Test-ServerAnswers) } 90)) { Fail 'the service does not answer after the update' }
Remove-LocalUser -Name $other

Step 'The uninstall removes the service'
$code = Invoke-Installer @('-Uninstall', '-Auto', '-Purge')
if (Get-Service -Name $name -ErrorAction SilentlyContinue) { Fail 'the service stays after the uninstall' }
if (Get-Process -Name 'neodesk-server' -ErrorAction SilentlyContinue) { Fail 'a server still runs after the uninstall' }

if ($script:failures -gt 0) { Write-Host "$($script:failures) check(s) failed"; exit 1 }
Write-Host 'Windows service checks passed'
exit 0
