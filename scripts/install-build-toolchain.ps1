# NeoDesk — OPTIONAL / developer toolchain (Windows)
# Production servers import signed neodesk-client releases; do not require this.
# Use only with NEODESK_CLIENT_GENERATOR_MODE=embedded for maintainer builds.
[CmdletBinding()]
param(
    [switch]$Install,
    [switch]$VerifyOnly,
    [switch]$Unattended,
    [string]$ToolchainRoot = 'C:\ProgramData\NeoDesk\toolchain',
    [string]$FlutterVersion = '3.24.5',
    # SHA-256 of flutter_windows_<FlutterVersion>-stable.zip, from Flutter's
    # releases_windows.json. Flutter serves no per-archive .sha256 file, so it
    # stands here next to the version and both move together.
    [string]$FlutterSha256 = 'b8a7485acd3c6fb23a76b7ac09f89e8d93d62fbff7147c6f5f8c5686d949eeac',
    [string]$VcpkgCommit = '9e593bb18ea69cc5095e012465dcd675a822ed0d',
    [string]$BuildEnvFile = 'C:\ProgramData\NeoDesk\build.env'
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
# A large download through Invoke-WebRequest crawls under Windows PowerShell 5.1
# while the progress bar is on: it redraws for every read, so the ~1 GB Flutter
# archive appears to hang for hours on a fresh server. Turn it off.
$ProgressPreference = 'SilentlyContinue'

# The pinned $FlutterSha256 belongs to the default $FlutterVersion. A custom
# version needs its own checksum, so say that plainly here instead of failing
# later with a confusing checksum mismatch.
if ($PSBoundParameters.ContainsKey('FlutterVersion') -and -not $PSBoundParameters.ContainsKey('FlutterSha256')) {
    throw 'Pass -FlutterSha256 together with -FlutterVersion: the checksum belongs to that version (take it from Flutter''s releases_windows.json).'
}

function Write-Info([string]$Message) {
    Write-Host "[toolchain] $Message" -ForegroundColor Cyan
}

function Write-Warn([string]$Message) {
    Write-Warning "[toolchain] $Message"
}

function Require-Administrator {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = [Security.Principal.WindowsPrincipal]::new($identity)
    if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        throw 'Run this script from an elevated PowerShell session.'
    }
}

# The rights of what this script makes: Administrators and SYSTEM change it,
# everybody else reads it.
function Get-LockedRights([switch]$File) {
    $flags = if ($File) { '' } else { 'OICI' }
    return "O:BAD:PAI(A;$flags;FA;;;BA)(A;$flags;FA;;;SY)(A;$flags;0x1200a9;;;BU)"
}

# SYSTEM, Administrators, Windows' installer, whoever owns a file, and the
# account this runs as.
function Get-TrustedSids {
    return @('S-1-5-18', 'S-1-5-32-544', 'S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464', 'S-1-3-4',
        [Security.Principal.WindowsIdentity]::GetCurrent().User.Value)
}

function Get-AccountName([Security.Principal.SecurityIdentifier]$Sid) {
    try { return $Sid.Translate([Security.Principal.NTAccount]).Value } catch { return $Sid.Value }
}

# Stops unless Path belongs to a trusted account and only such accounts have
# one of the Rights on it, and may replace the folders it lies in.
function Assert-Protected([string]$Path, [int]$Rights) {
    $trusted = Get-TrustedSids
    $asSid = [Security.Principal.SecurityIdentifier]
    $problem = ''
    for ($at = $Path; $at -and ($at -eq $Path -or (Split-Path -Parent $at)); $at = Split-Path -Parent $at) {
        $acl = Get-Acl -LiteralPath $at
        $owner = $acl.GetOwner($asSid)
        $others = @($acl.GetAccessRules($true, $true, $asSid) | Where-Object {
                "$($_.AccessControlType)" -eq 'Allow' -and -not ([int]$_.PropagationFlags -band 2) -and
                ([int]$_.FileSystemRights -band $Rights) -and $trusted -notcontains $_.IdentityReference.Value })
        if ((Get-Item -LiteralPath $at -Force).Attributes -band [IO.FileAttributes]::ReparsePoint) { $problem = 'is a link' }
        elseif ($trusted -notcontains $owner.Value) { $problem = "belongs to $(Get-AccountName $owner)" }
        elseif ($others.Count) { $problem = "may be changed by $(Get-AccountName $others[0].IdentityReference)" }
        if ($problem) {
            throw "$at $problem, and only administrators may change the build tools. Delete it if nobody needs it, or name another place with -ToolchainRoot and -BuildEnvFile, and start again."
        }
        $Rights = 0x100D0040 # delete, delete what is in it, change its rights or owner
    }
}

# Makes a folder, and the missing ones above it, with their rights from the
# start. One that is there stays as it is.
function New-LockedFolder([string]$Path) {
    $rights = New-Object Security.AccessControl.DirectorySecurity
    $rights.SetSecurityDescriptorSddlForm((Get-LockedRights))
    if ($PSVersionTable.PSVersion.Major -ge 6) {
        [void][IO.FileSystemAclExtensions]::Create([IO.DirectoryInfo]::new($Path), $rights)
    } else {
        [void][IO.Directory]::CreateDirectory($Path, $rights)
    }
}

# Writes a file in the toolchain's folder and moves it to Path, in place of
# one that is there. Its rights are its own: they stay when those of the
# folder it lies in change.
function Write-LockedFile([string]$Path, [string[]]$Lines) {
    $new = Join-Path $ToolchainRoot "$([Guid]::NewGuid().ToString('N')).new"
    Set-Content -LiteralPath $new -Value $Lines -Encoding UTF8
    $rights = New-Object Security.AccessControl.FileSecurity
    $rights.SetSecurityDescriptorSddlForm((Get-LockedRights -File))
    Set-Acl -LiteralPath $new -AclObject $rights
    Move-Item -LiteralPath $new -Destination $Path -Force
    Assert-Protected $Path 0x500D0156
}

function Test-Command([string]$Name) {
    return $null -ne (Get-Command $Name -ErrorAction SilentlyContinue)
}

function Refresh-ProcessPath {
    $machine = [Environment]::GetEnvironmentVariable('Path', 'Machine')
    $user = [Environment]::GetEnvironmentVariable('Path', 'User')
    $env:Path = "$machine;$user"
}

function Invoke-WingetInstall([string]$Id, [string]$Override = '') {
    if (-not (Test-Command 'winget')) {
        throw "winget is required to install $Id. Install App Installer or provision the tools manually."
    }
    $arguments = @(
        'install', '--id', $Id, '--exact', '--source', 'winget',
        '--accept-package-agreements', '--accept-source-agreements'
    )
    if ($Override) {
        $arguments += @('--override', $Override)
    }
    Write-Info "Installing $Id"
    & winget @arguments
    if ($LASTEXITCODE -ne 0) {
        throw "winget failed for $Id (exit $LASTEXITCODE)."
    }
    Refresh-ProcessPath
}

function Resolve-VsDevCmd {
    $vswhere = Join-Path ${env:ProgramFiles(x86)} 'Microsoft Visual Studio\Installer\vswhere.exe'
    if (-not (Test-Path -LiteralPath $vswhere)) {
        return ''
    }
    $installation = (& $vswhere -latest -products * `
        -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 `
        -property installationPath 2>$null | Select-Object -First 1).Trim()
    if (-not $installation) {
        return ''
    }
    $candidate = Join-Path $installation 'Common7\Tools\VsDevCmd.bat'
    if (Test-Path -LiteralPath $candidate) {
        return $candidate
    }
    return ''
}

function Install-Flutter {
    $flutterRoot = Join-Path $ToolchainRoot "flutter-$FlutterVersion"
    $flutterExe = Join-Path $flutterRoot 'bin\flutter.bat'
    if (Test-Path -LiteralPath $flutterExe) {
        Write-Info "Flutter already installed at $flutterRoot"
        return $flutterRoot
    }

    $archive = Join-Path $ToolchainRoot "flutter_windows_$FlutterVersion-stable.zip"
    $url = "https://storage.googleapis.com/flutter_infra_release/releases/stable/windows/flutter_windows_$FlutterVersion-stable.zip"
    Write-Info "Downloading Flutter $FlutterVersion"
    Invoke-WebRequest -Uri $url -OutFile $archive
    $expected = $FlutterSha256.Trim().ToLowerInvariant()
    if ($expected -notmatch '^[0-9a-f]{64}$') {
        throw "FlutterSha256 is not a SHA-256 digest: $FlutterSha256"
    }
    $actual = (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash.ToLowerInvariant()
    if ($actual -ne $expected) {
        throw "Flutter archive checksum mismatch: expected $expected, got $actual."
    }
    # Unpacked in the toolchain's folder, the files get its rights
    $extractRoot = Join-Path $ToolchainRoot "$([Guid]::NewGuid().ToString('N')).new"
    Expand-Archive -LiteralPath $archive -DestinationPath $extractRoot
    try {
        if (Test-Path -LiteralPath $flutterRoot) {
            throw "Flutter path exists but is incomplete: $flutterRoot"
        }
        Move-Item -LiteralPath (Join-Path $extractRoot 'flutter') -Destination $flutterRoot
    } finally {
        Remove-Item -LiteralPath $extractRoot -Recurse -Force -ErrorAction SilentlyContinue
        Remove-Item -LiteralPath $archive -Force -ErrorAction SilentlyContinue
    }
    return $flutterRoot
}

function Install-Vcpkg {
    $vcpkgRoot = Join-Path $ToolchainRoot 'vcpkg'
    $vcpkgExe = Join-Path $vcpkgRoot 'vcpkg.exe'
    if (-not (Test-Path -LiteralPath $vcpkgExe)) {
        if (Test-Path -LiteralPath $vcpkgRoot) {
            throw "vcpkg path exists but is incomplete: $vcpkgRoot"
        }
        Write-Info "Cloning pinned vcpkg commit $VcpkgCommit"
        # Send each program's stdout to the host, not down the pipeline: a
        # function returns all uncaptured output, so git's and bootstrap's
        # chatter would otherwise land in front of the path this returns (and
        # then in VCPKG_ROOT in build.env). Don't redirect their error stream:
        # under ErrorActionPreference='Stop', Windows PowerShell 5.1 turns the
        # first line a program writes to a redirected error stream into a
        # terminating error, and git writes its progress there. $LASTEXITCODE
        # still catches a real failure, and the text stays visible.
        git clone --filter=blob:none https://github.com/microsoft/vcpkg.git $vcpkgRoot | Out-Host
        if ($LASTEXITCODE -ne 0) { throw "vcpkg clone failed (exit $LASTEXITCODE)." }
        git -C $vcpkgRoot fetch --depth 1 origin $VcpkgCommit | Out-Host
        if ($LASTEXITCODE -ne 0) { throw "vcpkg fetch failed (exit $LASTEXITCODE)." }
        git -C $vcpkgRoot checkout --detach $VcpkgCommit | Out-Host
        if ($LASTEXITCODE -ne 0) { throw "vcpkg checkout failed (exit $LASTEXITCODE)." }
        & (Join-Path $vcpkgRoot 'bootstrap-vcpkg.bat') -disableMetrics | Out-Host
        if ($LASTEXITCODE -ne 0) {
            throw "vcpkg bootstrap failed (exit $LASTEXITCODE)."
        }
    }
    return $vcpkgRoot
}

function Install-Rust {
    $cargoHome = Join-Path $ToolchainRoot 'cargo-home'
    $rustupHome = Join-Path $ToolchainRoot 'rustup-home'
    New-Item -ItemType Directory -Path $cargoHome, $rustupHome -Force | Out-Null
    $env:CARGO_HOME = $cargoHome
    $env:RUSTUP_HOME = $rustupHome
    if (-not (Test-Command 'rustup')) {
        throw 'rustup was not found after installation.'
    }
    # `rustup toolchain install` is idempotent and places the toolchain under
    # RUSTUP_HOME, not a cargo.exe in CARGO_HOME\bin, so there is no such file to
    # guard on. Send rustup's stdout to the host so it stays visible and doesn't
    # land in front of the path this returns; don't redirect its error stream, or
    # under ErrorActionPreference='Stop' its progress would become a terminating
    # error. $LASTEXITCODE catches a real failure.
    & rustup toolchain install stable --profile minimal | Out-Host
    if ($LASTEXITCODE -ne 0) {
        throw "Rust toolchain installation failed (exit $LASTEXITCODE)."
    }
    & rustup default stable | Out-Host
    if ($LASTEXITCODE -ne 0) {
        throw "Rust default toolchain selection failed (exit $LASTEXITCODE)."
    }
    return $cargoHome
}

function Write-BuildEnvironment(
    [string]$FlutterRoot,
    [string]$VcpkgRoot,
    [string]$VsDevCmd,
    [string]$CargoHome
) {
    $python = (Get-Command python.exe -ErrorAction SilentlyContinue).Source
    if (-not $python) {
        $python = (Get-Command python -ErrorAction SilentlyContinue).Source
    }
    if (-not $python) {
        throw 'Python was not found after tool installation.'
    }
    $llvm = (Get-Command clang.exe -ErrorAction SilentlyContinue).Source
    $llvmRoot = if ($llvm) { Split-Path (Split-Path $llvm -Parent) -Parent } else { '' }
    $windowsSdk = ${env:WindowsSdkDir}
    if (-not $windowsSdk) {
        $windowsSdk = Join-Path ${env:ProgramFiles(x86)} 'Windows Kits\10'
    }
    # rustup keeps cargo.exe inside the toolchain under RUSTUP_HOME, not in
    # CARGO_HOME\bin, so ask rustup where it is rather than guessing the path.
    # No error-stream redirect (it would terminate under 'Stop'); a failure
    # leaves $cargo empty and the check below throws a clear message.
    $cargo = (& rustup which cargo | Select-Object -First 1)
    if ($cargo) { $cargo = $cargo.Trim() }
    if (-not $cargo -or -not (Test-Path -LiteralPath $cargo)) {
        throw 'cargo was not found via rustup after tool installation.'
    }
    $rustupHome = Join-Path $ToolchainRoot 'rustup-home'
    $lines = @(
        '# Generated by install-build-toolchain.ps1',
        "NEODESK_CLIENT_TOOLCHAIN_ROOT=$ToolchainRoot",
        "CARGO_HOME=$CargoHome",
        "RUSTUP_HOME=$rustupHome",
        "NEODESK_CLIENT_CARGO=$cargo",
        "NEODESK_CLIENT_FLUTTER=$(Join-Path $FlutterRoot 'bin\flutter.bat')",
        "NEODESK_CLIENT_PYTHON=$python",
        "NEODESK_CLIENT_VSDEVCMD=$VsDevCmd",
        "NEODESK_CLIENT_WINDOWS_SDK_DIR=$windowsSdk",
        "NEODESK_CLIENT_LLVM_ROOT=$llvmRoot",
        "VCPKG_ROOT=$VcpkgRoot",
        "PATH=$(Join-Path $FlutterRoot 'bin');$(Split-Path $cargo -Parent);$(Split-Path $python -Parent);$env:Path"
    )
    Write-LockedFile $BuildEnvFile $lines
    Write-Info "Wrote $BuildEnvFile"
}

function Invoke-Verify {
    $missing = [System.Collections.Generic.List[string]]::new()
    $flutter = if ($env:NEODESK_CLIENT_FLUTTER) { $env:NEODESK_CLIENT_FLUTTER } else { Join-Path $ToolchainRoot "flutter-$FlutterVersion\bin\flutter.bat" }
    $vcpkg = if ($env:VCPKG_ROOT) { Join-Path $env:VCPKG_ROOT 'vcpkg.exe' } else { Join-Path $ToolchainRoot 'vcpkg\vcpkg.exe' }
    $cargo = if ($env:NEODESK_CLIENT_CARGO) {
        $env:NEODESK_CLIENT_CARGO
    } elseif (Test-Command 'rustup') {
        # rustup keeps cargo.exe inside the toolchain under RUSTUP_HOME, not in
        # CARGO_HOME\bin, so ask rustup where it is (as Write-BuildEnvironment
        # does) rather than guessing a path that is never there. No error-stream
        # redirect: under 'Stop' it would turn rustup's first stderr line into a
        # terminating error.
        $env:RUSTUP_HOME = Join-Path $ToolchainRoot 'rustup-home'
        $resolved = (& rustup which cargo | Select-Object -First 1)
        if ($resolved) { $resolved.Trim() } else { '' }
    } else {
        ''
    }
    $python = if ($env:NEODESK_CLIENT_PYTHON) { $env:NEODESK_CLIENT_PYTHON } else { (Get-Command python.exe -ErrorAction SilentlyContinue).Source }
    $vsDevCmd = if ($env:NEODESK_CLIENT_VSDEVCMD) { $env:NEODESK_CLIENT_VSDEVCMD } else { Resolve-VsDevCmd }
    $checks = [ordered]@{
        cargo = $cargo
        flutter = $flutter
        python = $python
        vcpkg = $vcpkg
        msvc = $vsDevCmd
        windows_sdk = if ($env:NEODESK_CLIENT_WINDOWS_SDK_DIR) {
            Join-Path $env:NEODESK_CLIENT_WINDOWS_SDK_DIR 'Include'
        } else {
            Join-Path ${env:ProgramFiles(x86)} 'Windows Kits\10\Include'
        }
    }
    foreach ($entry in $checks.GetEnumerator()) {
        if ($entry.Value -and (Test-Path -LiteralPath $entry.Value)) {
            Write-Host ("  OK   {0,-14} {1}" -f $entry.Key, $entry.Value) -ForegroundColor Green
        } else {
            $missing.Add($entry.Key)
            Write-Host ("  MISS {0,-14} {1}" -f $entry.Key, $entry.Value) -ForegroundColor Red
        }
    }
    if ($missing.Count) {
        throw "Windows builder toolchain is incomplete: $($missing -join ', ')"
    }
    Write-Info 'Windows x64/ARM64 local provider prerequisites are present.'
}

if (-not $Install -and -not $VerifyOnly) {
    Write-Host 'Usage: install-build-toolchain.ps1 -Install [-Unattended] or -VerifyOnly'
    exit 2
}

if ($Install) {
    Require-Administrator
    $ToolchainRoot = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($ToolchainRoot)
    $BuildEnvFile = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($BuildEnvFile)
    New-LockedFolder $ToolchainRoot
    Assert-Protected $ToolchainRoot 0x500D0156 # write, add, delete, change its attributes, rights or owner
    New-LockedFolder (Split-Path -Parent $BuildEnvFile)
    Assert-Protected (Split-Path -Parent $BuildEnvFile) 0x100D0040
    if (-not (Test-Command 'git')) {
        Invoke-WingetInstall 'Git.Git'
    }
    if (-not (Test-Command 'python')) {
        Invoke-WingetInstall 'Python.Python.3.12'
    }
    if (-not (Resolve-VsDevCmd)) {
        Invoke-WingetInstall 'Microsoft.VisualStudio.2022.BuildTools' `
            '--wait --passive --norestart --add Microsoft.VisualStudio.Workload.VCTools --includeRecommended'
    }
    if (-not (Test-Command 'clang')) {
        Invoke-WingetInstall 'LLVM.LLVM'
    }
    if (-not (Test-Command 'rustup')) {
        Invoke-WingetInstall 'Rustlang.Rustup'
    }
    $flutterRoot = Install-Flutter
    $vcpkgRoot = Install-Vcpkg
    $cargoHome = Install-Rust
    $vsDevCmd = Resolve-VsDevCmd
    if (-not $vsDevCmd) {
        throw 'Visual Studio C++ workload or VsDevCmd.bat was not found.'
    }
    Write-BuildEnvironment $flutterRoot $vcpkgRoot $vsDevCmd $cargoHome
}

Invoke-Verify
