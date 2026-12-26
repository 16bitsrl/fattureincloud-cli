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

# Whether the output has $text. PowerShell 5.1 wraps error messages at the
# console width, even inside words, so whitespace does not count.
function Test-Output($r, $text) { ($r.Output -replace '\s').Contains(($text -replace '\s')) }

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
    if ($r.Code -eq 0 -or -not (Test-Output $r 'does not match its checksum')) { Write-Host $r.Output; Fail 'checksum mismatch accepted' }
    if ((Get-Version $pinned) -ne 'fic 9.9.8') { Fail 'the installed fic was changed' }
    Assert-Clean $pinned

    Write-Host '== reinstall over an existing fic.exe'
    $r = Invoke-Installer $pinned '9.9.9'
    if ($r.Code -ne 0 -or (Get-Version $pinned) -ne 'fic 9.9.9') { Write-Host $r.Output; Fail 'reinstall' }
    if (Test-Path (Join-Path $pinned '.fic-old')) { Fail '.fic-old left behind' }

    if ($onWindows) {
        Write-Host '== files kept busy for a moment (antivirus) do not stop the install'
        # Like a scan, the helper keeps both files open so that they cannot be
        # renamed: fic.exe from the start, the new one as soon as it appears.
        $ready = Join-Path $work 'busy-ready'
        $done = Join-Path $work 'busy-done'
        $helper = Join-Path $work 'busy.ps1'
        Set-Content -Path $helper -Value @'
param($dir, $ready, $done)
$old = [IO.File]::Open((Join-Path $dir 'fic.exe'), 'Open', 'Read', 'Read')
Set-Content -Path $ready -Value 'ready'
$new = $null
for ($i = 0; -not $new -and $i -lt 6000; $i++) {
    $file = Get-ChildItem -Force -Path $dir -Filter '.fic-new-*' | Select-Object -First 1
    if ($file) { try { $new = [IO.File]::Open($file.FullName, 'Open', 'Read', 'Read') } catch { } }
    if (-not $new) { Start-Sleep -Milliseconds 5 }
}
Start-Sleep -Milliseconds 1500
$old.Close()
Start-Sleep -Milliseconds 1500
if ($new) { $new.Close(); Set-Content -Path $done -Value 'done' }
'@
        $busy = Start-Process -PassThru -NoNewWindow -FilePath $shell -ArgumentList '-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', $helper, $pinned, $ready, $done
        for ($i = 0; -not (Test-Path $ready); $i++) {
            if ($i -gt 300) { Fail 'the helper did not open fic.exe' }
            Start-Sleep -Milliseconds 100
        }
        $r = Invoke-Installer $pinned '9.9.8'
        $busy | Wait-Process -Timeout 60
        if (-not (Test-Path $done)) { Fail 'the helper did not open the new file' }
        if ($r.Code -ne 0 -or (Get-Version $pinned) -ne 'fic 9.9.8') { Write-Host $r.Output; Fail 'install with busy files' }
        if (Test-Path (Join-Path $pinned '.fic-old')) { Fail '.fic-old left behind' }
        Assert-Clean $pinned
    }

    Write-Host '== build provenance with gh: checked when possible, a mismatch stops the install'
    # A fake gh: FAKE_GH picks how `gh attestation` behaves.
    $ghDir = Join-Path $work 'gh'
    New-Item -ItemType Directory -Path $ghDir | Out-Null
    if ($onWindows) {
        # goto, not nested (...) blocks: `exit /b 1` inside them reaches PowerShell as 0.
        Set-Content -Path (Join-Path $ghDir 'gh.cmd') -Value @'
@echo off
echo %*>> "%FAKE_GH_LOG%"
if "%1 %2"=="attestation --help" goto help
if "%1 %2"=="attestation verify" goto %FAKE_GH%
exit /b 0
:help
if not "%FAKE_GH%"=="old" exit /b 0
echo unknown command "attestation" for "gh" 1>&2
exit /b 1
:ok
echo Verification succeeded!
exit /b 0
:offline
echo Error: failed to fetch attestations: dial tcp: lookup api.github.com: no such host 1>&2
exit /b 1
:mismatch
echo X No attestations found for subject sha256:0000 1>&2
exit /b 1
'@
    } else {
        Set-Content -Path (Join-Path $ghDir 'gh') -Value @'
#!/bin/sh
echo "$*" >> "$FAKE_GH_LOG"
case "$1 $2" in
    "auth status") exit 0 ;;
    "attestation --help") [ "$FAKE_GH" != old ] || { echo 'unknown command "attestation" for "gh"' >&2; exit 1; }; exit 0 ;;
    "attestation verify")
        case "$FAKE_GH" in
            ok) echo "Verification succeeded!" ;;
            offline) echo "Error: failed to fetch attestations: dial tcp: lookup api.github.com: no such host" >&2; exit 1 ;;
            mismatch) echo "X No attestations found for subject sha256:0000" >&2; exit 1 ;;
        esac ;;
esac
'@
        & chmod 755 (Join-Path $ghDir 'gh')
    }
    $savedPath = $env:PATH
    $env:PATH = "$ghDir$([IO.Path]::PathSeparator)$env:PATH"
    $env:FAKE_GH_LOG = Join-Path $work 'gh.log'
    $env:FIC_TEST_PROVENANCE = '1'
    $results = @{}
    try {
        foreach ($mode in 'ok', 'old', 'offline', 'mismatch') {
            $env:FAKE_GH = $mode
            Set-Content -Path $env:FAKE_GH_LOG -Value ''
            $r = Invoke-Installer (Join-Path $work "gh-$mode") '9.9.9'
            $r.Log = Get-Content -Raw $env:FAKE_GH_LOG
            $results[$mode] = $r
        }
    } finally {
        $env:PATH = $savedPath
        Remove-Item Env:FAKE_GH, Env:FAKE_GH_LOG, Env:FIC_TEST_PROVENANCE -ErrorAction SilentlyContinue
    }
    $r = $results['ok']
    if ($r.Code -ne 0 -or $r.Output -notmatch 'Build provenance verified with gh') { Write-Host $r.Output; Fail 'install with a verified provenance' }
    if ($r.Log -notmatch "attestation verify .*fic_windows_$arch\.zip --repo 16bitsrl/fattureincloud-cli") { Write-Host $r.Log; Fail 'gh attestation verify not called' }
    $r = $results['old']
    if ($r.Code -ne 0 -or $r.Output -notmatch 'Build provenance not checked') { Write-Host $r.Output; Fail 'install with a gh without attestation' }
    if ($r.Log -match 'attestation verify') { Fail 'an old gh was asked to verify' }
    $r = $results['offline']
    if ($r.Code -ne 0 -or $r.Output -notmatch 'Build provenance not checked' -or $r.Output -notmatch 'no such host') { Write-Host $r.Output; Fail 'install when gh cannot check' }
    if ((Get-Version (Join-Path $work 'gh-offline')) -ne 'fic 9.9.9') { Fail 'offline gh: not installed' }
    $r = $results['mismatch']
    if ($r.Code -eq 0 -or -not (Test-Output $r 'No attestations found') -or -not (Test-Output $r 'nothing was installed')) { Write-Host $r.Output; Fail 'installed a file without a valid provenance' }
    if (Test-Path (Join-Path $work 'gh-mismatch/fic.exe')) { Fail 'a provenance mismatch left a binary behind' }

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
