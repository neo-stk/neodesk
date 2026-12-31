# Checks the rights install-build-toolchain.ps1 gives its folder and
# build.env, with real folders on Windows. Its functions are loaded from
# the script's syntax tree. Without an administrator's rights this account
# stands in for the Administrators. Only this account, administrators and SYSTEM
# may have rights on the folder it works in, as on a usual TEMP.
#
#   powershell -NoProfile -File scripts/test-build-toolchain.ps1 [-Folder PATH]
param([string]$Folder = $env:TEMP)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$tokens = $null
$parseErrors = $null
$ast = [System.Management.Automation.Language.Parser]::ParseFile((Join-Path $PSScriptRoot 'install-build-toolchain.ps1'), [ref]$tokens, [ref]$parseErrors)
if ($parseErrors.Count -gt 0) { throw "install-build-toolchain.ps1 does not parse: $($parseErrors[0].Message)" }
foreach ($fn in $ast.FindAll({ $args[0] -is [System.Management.Automation.Language.FunctionDefinitionAst] }, $false)) {
    . ([scriptblock]::Create($fn.Extent.Text))
}

$script:failures = 0
function Fail([string]$Message) { Write-Host "FAIL: $Message"; $script:failures++ }

$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$elevated = ([Security.Principal.WindowsPrincipal]$identity).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
$admins = if ($elevated) { 'S-1-5-32-544' } else { $identity.User.Value }
$scriptRights = @((Get-LockedRights), (Get-LockedRights -File))
if (($scriptRights -join ' ') -ne 'O:BAD:PAI(A;OICI;FA;;;BA)(A;OICI;FA;;;SY)(A;OICI;0x1200a9;;;BU) O:BAD:PAI(A;;FA;;;BA)(A;;FA;;;SY)(A;;0x1200a9;;;BU)') {
    Fail "the script gives the rights $scriptRights"
}
function Get-LockedRights([switch]$File) { return $scriptRights[[int][bool]$File].Replace('BA', $admins) }

# Gives other accounts rights on a folder or file, as icacls writes them
function Add-Right([string]$Path, [string]$Right) {
    $null = & icacls $Path /grant "*$Right"
    if ($LASTEXITCODE) { throw "icacls failed for $Path (exit $LASTEXITCODE)" }
}
# The reason Assert-Protected stops with, or nothing
function Get-Refusal([string]$Path, [int]$Rights = 0x500D0156) {
    try { Assert-Protected $Path $Rights } catch { return "$_" }
}
function Test-Refused([string]$What, [string]$Reason, [string]$Expected) {
    if (-not $Expected -and $Reason) { Fail "${What}: $Reason" }
    if ($Expected -and $Reason -notlike "*$Expected*Delete it*-ToolchainRoot*") { Fail "${What}: '$Reason', expected '$Expected'" }
}

$work = Join-Path $Folder "neodesk-toolchain-test-$([Guid]::NewGuid().ToString('N'))"
$above = Join-Path $work 'NeoDesk'
$ToolchainRoot = Join-Path $above 'toolchain'
try {
    # A new folder has its rights from the start, with the ones above it,
    # and hands them down to Flutter (here an archive with one file)
    New-LockedFolder $ToolchainRoot
    $FlutterVersion = '1.2.3'
    $source = Join-Path $work 'flutter'
    New-Item -ItemType Directory -Path (Join-Path $source 'bin') | Out-Null
    Set-Content -LiteralPath (Join-Path $source 'bin\flutter.bat') -Value 'x'
    Compress-Archive -Path $source -DestinationPath "$source.zip"
    function Invoke-WebRequest([string]$Uri, [string]$OutFile) { Copy-Item -LiteralPath "$source.zip" -Destination $OutFile }

    # Flutter serves no per-archive checksum file, so the install script takes
    # the expected SHA-256 as a parameter and verifies the download against it.
    # A wrong checksum must stop the install before Flutter is unpacked.
    $badRoot = Join-Path $work 'bad'
    New-LockedFolder $badRoot
    $goodRoot = $ToolchainRoot
    $ToolchainRoot = $badRoot
    $FlutterSha256 = '0000000000000000000000000000000000000000000000000000000000000000'
    $refused = $false
    try { Install-Flutter | Out-Null } catch { $refused = "$_" -like '*checksum mismatch*' }
    if (-not $refused) { Fail 'a wrong checksum did not stop the Flutter install' }
    if (Test-Path -LiteralPath (Join-Path $badRoot 'flutter-1.2.3')) { Fail 'Flutter was unpacked despite a wrong checksum' }
    $ToolchainRoot = $goodRoot

    # The matching checksum (the mock archive's own hash) lets the install through
    $FlutterSha256 = (Get-FileHash -LiteralPath "$source.zip" -Algorithm SHA256).Hash
    $flutter = Join-Path (Install-Flutter) 'bin\flutter.bat'
    if ("$(Get-ChildItem -LiteralPath $ToolchainRoot)" -notlike '*flutter-1.2.3' -or @(Get-ChildItem -LiteralPath $ToolchainRoot).Count -ne 1) { Fail 'something is left beside Flutter' }
    foreach ($path in @($work, $above, $ToolchainRoot, $flutter)) {
        $rules = @((Get-Acl -LiteralPath $path).GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier]) | ForEach-Object { "$($_.IdentityReference) $([int]$_.FileSystemRights)" }) | Sort-Object
        $expected = @("$admins 2032127", 'S-1-5-18 2032127', 'S-1-5-32-545 1179817') | Sort-Object
        if (($rules -join ', ') -ne ($expected -join ', ')) { Fail "rights of ${path}: $($rules -join ', ')" }
    }
    Test-Refused 'a new folder' (Get-Refusal $ToolchainRoot) ''

    # build.env takes the place of a file others could change
    $file = Join-Path $above 'build.env'
    Set-Content -LiteralPath $file -Value 'OLD=1'
    Add-Right $file 'S-1-5-11:(M)'
    Test-Refused 'a file others change' (Get-Refusal $file) 'may be changed by'
    Write-LockedFile $file @('A=1', 'B=2')
    if (((Get-Content -LiteralPath $file) -join ' ') -ne 'A=1 B=2') { Fail 'build.env has other content' }
    if (@(Get-ChildItem -LiteralPath $ToolchainRoot).Count -ne 1) { Fail 'the new file stays in the toolchain folder' }
    Test-Refused 'the new build.env' (Get-Refusal $file) ''

    # What others may do above it: add something and change what they
    # added, but not replace. build.env doesn't take that on.
    Add-Right $above 'S-1-5-11:(OI)(CI)(IO)(M)'
    Add-Right $above 'S-1-5-32-545:(CI)(WD,AD)'
    Test-Refused 'others add folders above' (Get-Refusal $file) ''
    Add-Right $above 'S-1-5-11:(DC)'
    Test-Refused 'others delete what is above' (Get-Refusal $ToolchainRoot) "$above may be changed by"

    # A folder that is there and open to others stays as it is
    $open = Join-Path $work 'open'
    New-LockedFolder $open
    Add-Right $open 'S-1-5-11:(OI)(CI)(M)'
    $before = (Get-Acl -LiteralPath $open).Sddl
    New-LockedFolder $open
    if ((Get-Acl -LiteralPath $open).Sddl -ne $before) { Fail 'the rights of a folder that is there have changed' }
    Test-Refused 'a folder others change' (Get-Refusal $open) 'may be changed by'

    $link = Join-Path $work 'link'
    New-Item -ItemType Junction -Path $link -Value $work | Out-Null
    Test-Refused 'a link' (Get-Refusal $link) 'is a link'
    [IO.Directory]::Delete($link)

    # This account is somebody else now
    function Get-TrustedSids { return @('S-1-5-18') }
    Test-Refused 'a folder of somebody else' (Get-Refusal $work) "belongs to $(Get-AccountName $admins)"
} finally {
    Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue
}

if ($script:failures) { throw "$($script:failures) checks failed" }
Write-Host 'The build toolchain keeps its folder and build.env to administrators.'
