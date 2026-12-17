# End-to-end test of install.ps1 (and, on Windows, `fic upgrade`) against a
# local fake release server. Needs go. Runs on Windows; on macOS/Linux with
# pwsh it tests the installer logic with a native binary named fic.exe.

$ErrorActionPreference = 'Stop'
$root = (Resolve-Path (Join-Path $PSScriptRoot '../..')).Path
$work = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid())
New-Item -ItemType Directory -Path $work | Out-Null
$onWindows = $IsWindows -ne $false
$arch = (& go env GOARCH).Trim()
if (-not $onWindows) { $env:PROCESSOR_ARCHITECTURE = if ($arch -eq 'arm64') { 'ARM64' } else { 'AMD64' } }
$shell = (Get-Process -Id $PID).Path
$server = $null

function Fail($message) { throw "FAIL: $message" }

function New-Release($version) {
    $dir = Join-Path $work "releases/v$version"
    $stage = Join-Path $work "stage-$version"
    New-Item -ItemType Directory -Force -Path $dir, $stage | Out-Null
    Push-Location $root
    try {
        $env:CGO_ENABLED = '0'
        & go build -trimpath -ldflags "-X main.version=$version" -o (Join-Path $stage 'fic.exe') ./cmd/fic
        if ($LASTEXITCODE -ne 0) { Fail "build of $version" }
    } finally { Pop-Location }
    $zip = "fic_windows_$arch.zip"
    Compress-Archive -Path (Join-Path $stage 'fic.exe') -DestinationPath (Join-Path $dir $zip)
    $hash = (Get-FileHash (Join-Path $dir $zip) -Algorithm SHA256).Hash.ToLower()
    Set-Content -Path (Join-Path $dir 'checksums.txt') -Value "$hash  $zip"
    return $dir
}

function Invoke-Installer($installDir, $version) {
    $ErrorActionPreference = 'Continue'  # PowerShell 5.1: stderr of a child is not a failure
    $env:FIC_INSTALL_DIR = $installDir
    $env:FIC_VERSION = $version
    $out = & $shell -NoProfile -ExecutionPolicy Bypass -File (Join-Path $root 'install.ps1') 2>&1 | Out-String
    return @{ Code = $LASTEXITCODE; Output = $out }
}

function Get-Version($dir) { (& (Join-Path $dir 'fic.exe') --version | Out-String).Trim() }

function Assert-Clean($dir) {
    if (Get-ChildItem -Force -Path $dir -Filter '.fic-new-*' -ErrorAction SilentlyContinue) { Fail "temp files left in $dir" }
}

try {
    Write-Host '== building fake releases 9.9.8 and 9.9.9'
    New-Release '9.9.8' | Out-Null
    New-Release '9.9.9' | Out-Null
    $bad = New-Release '9.9.7'
    Set-Content -Path (Join-Path $bad 'checksums.txt') -Value ('0' * 64 + "  fic_windows_$arch.zip")

    Push-Location $root
    & go build -o (Join-Path $work 'fakerelease.exe') ./tests/Install/fakerelease
    Pop-Location
    $urlFile = Join-Path $work 'url'
    $server = Start-Process -PassThru -NoNewWindow -FilePath (Join-Path $work 'fakerelease.exe') -ArgumentList '-dir', (Join-Path $work 'releases'), '-latest', '9.9.9', '-url-file', $urlFile
    for ($i = 0; -not (Test-Path $urlFile) -or -not (Get-Content $urlFile); $i++) {
        if ($i -gt 100) { Fail 'fake release server did not start' }
        Start-Sleep -Milliseconds 100
    }
    $base = (Get-Content $urlFile).Trim()
    $env:FIC_DOWNLOAD_BASE = "$base/releases"
    $env:FIC_RELEASES_API = "$base/api"
    $env:FIC_NO_UPDATE_CHECK = '1'

    Write-Host '== latest release'
    $r = Invoke-Installer (Join-Path $work 'latest') ''
    if ($r.Code -ne 0) { Write-Host $r.Output; Fail 'install of latest' }
    if ((Get-Version (Join-Path $work 'latest')) -ne 'fic 9.9.9') { Fail 'latest is not 9.9.9' }
    if ($r.Output -notmatch 'Next: fic auth login') { Fail 'no next step' }
    Assert-Clean (Join-Path $work 'latest')

    Write-Host '== pinned version'
    $pinned = Join-Path $work 'pinned'
    $r = Invoke-Installer $pinned 'v9.9.8'
    if ($r.Code -ne 0) { Write-Host $r.Output; Fail 'install of pinned' }
    if ((Get-Version $pinned) -ne 'fic 9.9.8') { Fail 'pinned version not installed' }

    Write-Host '== missing version fails cleanly'
    $missing = Join-Path $work 'missing'
    $r = Invoke-Installer $missing '8.8.8'
    if ($r.Code -eq 0) { Fail 'install of a missing version should fail' }
    if (Test-Path (Join-Path $missing 'fic.exe')) { Fail 'a failed install left a binary behind' }

    Write-Host '== checksum mismatch keeps the installed fic'
    $r = Invoke-Installer $pinned '9.9.7'
    if ($r.Code -eq 0 -or $r.Output -notmatch 'does not match its checksum') { Write-Host $r.Output; Fail 'checksum mismatch accepted' }
    if ((Get-Version $pinned) -ne 'fic 9.9.8') { Fail 'the installed fic was changed' }
    Assert-Clean $pinned

    Write-Host '== reinstall over an existing fic.exe'
    $r = Invoke-Installer $pinned '9.9.9'
    if ($r.Code -ne 0 -or (Get-Version $pinned) -ne 'fic 9.9.9') { Write-Host $r.Output; Fail 'reinstall' }
    if (Test-Path (Join-Path $pinned '.fic-old')) { Fail '.fic-old left behind' }

    if ($onWindows) {
        Write-Host '== fic upgrade replaces the running fic.exe'
        $r = Invoke-Installer $pinned '9.9.8'
        $ErrorActionPreference = 'Continue'
        & (Join-Path $pinned 'fic.exe') upgrade
        $code = $LASTEXITCODE
        $ErrorActionPreference = 'Stop'
        if ($code -ne 0) { Fail 'fic upgrade' }
        if ((Get-Version $pinned) -ne 'fic 9.9.9') { Fail 'fic upgrade did not install 9.9.9' }
        Assert-Clean $pinned
    }
    Write-Host 'OK'
} finally {
    if ($server) { Stop-Process -Id $server.Id -ErrorAction SilentlyContinue }
    Remove-Item Env:FIC_INSTALL_DIR, Env:FIC_VERSION, Env:FIC_DOWNLOAD_BASE, Env:FIC_RELEASES_API -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
}
