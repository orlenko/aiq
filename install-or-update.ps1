<#
.SYNOPSIS
Install or update aiq on Windows from this checkout. No administrator rights needed.

.DESCRIPTION
Fast-forwards this checkout, builds aiq into ~\.local\bin, refreshes its shims, puts the
shim directory and ~\.local\bin first on your user PATH, and installs or restarts the
daemon as a Task Scheduler task that starts at logon.

Requires Git and Go (see go.mod). aiq's per-account homes are made of symbolic links,
so Windows needs Developer Mode on (Settings > System > For developers).

.PARAMETER NoPull
Build the current checkout, including local changes.

.PARAMETER NoDaemon
Install the binary and shims without changing the daemon task.
#>
[CmdletBinding()]
param(
    [switch]$NoPull,
    [switch]$NoDaemon
)

$ErrorActionPreference = 'Stop'

function Fail([string]$Message) {
    Write-Error "aiq install: $Message" -ErrorAction Continue
    exit 1
}

$repoDir = $PSScriptRoot
Set-Location -LiteralPath $repoDir
if (-not (Test-Path 'go.mod') -or -not (Test-Path 'cmd\aiq')) { Fail 'run this script from an aiq checkout' }
foreach ($command in 'git', 'go') {
    if (-not (Get-Command $command -ErrorAction SilentlyContinue)) { Fail "$command is required; install it and retry" }
}

if (-not $NoPull) {
    if (git status --porcelain) { Fail 'checkout has local changes; commit/stash them or use -NoPull' }
    git symbolic-ref --quiet HEAD *> $null
    if ($LASTEXITCODE -ne 0) { Fail 'checkout is detached; switch to a tracking branch or use -NoPull' }
    git rev-parse --verify '@{upstream}' *> $null
    if ($LASTEXITCODE -ne 0) { Fail 'branch has no upstream; configure it or use -NoPull' }
    Write-Host "Updating $repoDir"
    git pull --ff-only
    if ($LASTEXITCODE -ne 0) { Fail 'git pull failed' }
    # Pull may update this script too. Run the new copy before installing anything.
    $rest = @('-NoPull')
    if ($NoDaemon) { $rest += '-NoDaemon' }
    & powershell -NoProfile -ExecutionPolicy Bypass -File (Join-Path $repoDir 'install-or-update.ps1') @rest
    exit $LASTEXITCODE
}

# Developer Mode lets an ordinary user create the symbolic links account homes are made of.
$devMode = Get-ItemProperty -Path 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\AppModelUnlock' -Name AllowDevelopmentWithoutDevLicense -ErrorAction SilentlyContinue
if (-not $devMode -or $devMode.AllowDevelopmentWithoutDevLicense -ne 1) {
    Write-Warning 'Developer Mode is off, so aiq cannot create account homes (they are made of symbolic links). Turn it on in Settings > System > For developers.'
}

$installDir = Join-Path $HOME '.local\bin'
New-Item -ItemType Directory -Force -Path $installDir | Out-Null
$target = Join-Path $installDir 'aiq.exe'
$build = Join-Path $installDir (".aiq-build-{0}.exe" -f [guid]::NewGuid().ToString('N'))
Write-Host "Building aiq in $repoDir"
go build -o $build ./cmd/aiq
if ($LASTEXITCODE -ne 0) { Fail 'go build failed' }
# Windows will not overwrite a running program, but it will rename one.
Get-ChildItem -LiteralPath $installDir -Filter 'aiq.exe.old-*' -ErrorAction SilentlyContinue | Remove-Item -Force -ErrorAction SilentlyContinue
if (Test-Path -LiteralPath $target) {
    Move-Item -LiteralPath $target -Destination ("$target.old-{0}" -f (Get-Date -Format 'yyyyMMddHHmmss')) -Force
}
Move-Item -LiteralPath $build -Destination $target
Write-Host "Installed $target"

& $target shim install
if ($LASTEXITCODE -ne 0) { Fail 'aiq shim install failed' }
$shimsDir = (& $target shim path).Trim()

# Put the shims, then ~\.local\bin, first on the user PATH. Read and write the raw value
# so entries such as %USERPROFILE%\bin stay unexpanded.
$key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
$raw = $key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
$entries = @($raw -split ';' | Where-Object { $_ -ne '' })
$lead = @($shimsDir, $installDir)
$rest = @($entries | Where-Object {
        $expanded = [Environment]::ExpandEnvironmentVariables($_).TrimEnd('\')
        -not ($lead | Where-Object { $_.TrimEnd('\') -ieq $expanded })
    })
$newPath = (@($lead) + $rest) -join ';'
if ($newPath -ne $raw) {
    $key.SetValue('Path', $newPath, [Microsoft.Win32.RegistryValueKind]::ExpandString)
    # The registry write alone tells no one. Removing a user variable that is not there
    # changes nothing and makes .NET announce the change, so new terminals read it.
    [Environment]::SetEnvironmentVariable('AIQ_PATH_CHANGED', $null, 'User')
    Write-Host "Put $shimsDir and $installDir first on your user PATH; new terminals pick it up."
}
$key.Close()
$env:Path = (@($lead) + @($env:Path -split ';' | Where-Object { $_ -ne '' })) -join ';'

if (-not $NoDaemon) {
    & $target daemon install
    if ($LASTEXITCODE -ne 0) { Fail 'aiq daemon install failed' }
    # Registration returns before the daemon's HTTP listener is ready.
    $ready = $false
    for ($attempt = 0; $attempt -lt 15; $attempt++) {
        $daemonStatus = (& $target daemon status) -join "`n"
        if ($daemonStatus -match 'daemon:  running at ') { $ready = $true; break }
        Start-Sleep -Seconds 1
    }
    Write-Host $daemonStatus
    if (-not $ready) { Fail 'daemon did not become ready; check the log shown above' }
}
Write-Host "`nInstallation complete. Open a new terminal so the PATH change applies."
