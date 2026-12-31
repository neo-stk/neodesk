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
    [string]$VcpkgCommit = '9e593bb18ea69cc5095e012465dcd675a822ed0d',
    [string]$BuildEnvFile = 'C:\ProgramData\NeoDesk\build.env'
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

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
    $checksumUrl = "$url.sha256"
    Write-Info "Downloading Flutter $FlutterVersion"
    Invoke-WebRequest -Uri $url -OutFile $archive
    $checksumFile = "$archive.sha256"
    try {
        Invoke-WebRequest -Uri $checksumUrl -OutFile $checksumFile
        $expected = (Get-Content -LiteralPath $checksumFile -Raw).Trim().Split(' ')[0].ToLowerInvariant()
        $actual = (Get-FileHash -LiteralPath $archive -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($expected -notmatch '^[0-9a-f]{64}$' -or $actual -ne $expected) {
            throw 'Flutter archive checksum verification failed.'
        }
    } finally {
        Remove-Item -LiteralPath $checksumFile -Force -ErrorAction SilentlyContinue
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
        git clone --filter=blob:none https://github.com/microsoft/vcpkg.git $vcpkgRoot
        git -C $vcpkgRoot fetch --depth 1 origin $VcpkgCommit
        git -C $vcpkgRoot checkout --detach $VcpkgCommit
        & (Join-Path $vcpkgRoot 'bootstrap-vcpkg.bat') -disableMetrics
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
    if (-not (Test-Path -LiteralPath (Join-Path $cargoHome 'bin\cargo.exe'))) {
        if (-not (Test-Command 'rustup')) {
            throw 'rustup was not found after installation.'
        }
        & rustup toolchain install stable --profile minimal
        if ($LASTEXITCODE -ne 0) {
            throw "Rust toolchain installation failed (exit $LASTEXITCODE)."
        }
        & rustup default stable
        if ($LASTEXITCODE -ne 0) {
            throw "Rust default toolchain selection failed (exit $LASTEXITCODE)."
        }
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
    $cargo = Join-Path $CargoHome 'bin\cargo.exe'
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
    } else {
        Join-Path $ToolchainRoot 'cargo-home\bin\cargo.exe'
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
