# Install the Fatture in Cloud CLI (fic) on Windows: one native binary, no PHP needed.
#
#   irm https://raw.githubusercontent.com/16bitsrl/fattureincloud-cli/main/install.ps1 | iex
#
# Environment variables:
#   FIC_VERSION      version to install, e.g. 2.1.0 (default: the latest release)
#   FIC_INSTALL_DIR  target folder (default: %LOCALAPPDATA%\fic\bin, added to the user PATH)
#
# The download is checked against the release's checksums.txt (SHA-256).
# When the GitHub CLI (gh) is installed and signed in, the build provenance
# is verified too (gh attestation verify): a file GitHub did not build for
# this repository stops the installation. Without gh, or when gh cannot
# check (too old, offline, API error), the verified checksum is enough.
#
# FIC_DOWNLOAD_BASE points the script at a fake release server for tests
# (default https://github.com/16bitsrl/fattureincloud-cli/releases). It never
# turns off the checksum verification; it skips the provenance check, unless
# FIC_TEST_PROVENANCE=1 (tests with a fake gh).

# Runs a program quietly and tells whether it succeeded. Windows PowerShell
# 5.1 turns redirected stderr into errors, so they must not stop the script.
function Test-Program([string]$File, [string[]]$Arguments) {
    $ErrorActionPreference = 'Continue'
    & $File @Arguments *> $null
    return $LASTEXITCODE -eq 0
}

# Runs a program and returns its exit code and output (stdout and stderr).
function Invoke-Program([string]$File, [string[]]$Arguments) {
    $ErrorActionPreference = 'Continue'
    $out = & $File @Arguments 2>&1 | ForEach-Object { "$_" } | Out-String
    return @{ Code = $LASTEXITCODE; Output = $out.Trim() }
}

# Checks the build provenance of $Path with gh. Only a file GitHub did not
# build for this repository stops the installation.
function Test-Provenance([string]$Path, [string]$Asset, [string]$Repo) {
    if (-not (Test-Program 'gh' @('attestation', '--help'))) {
        Write-Host 'Build provenance not checked: this gh has no "gh attestation" (update gh to check it).'
        return
    }
    $r = Invoke-Program 'gh' @('attestation', 'verify', $Path, '--repo', $Repo)
    if ($r.Code -eq 0) {
        Write-Host 'Build provenance verified with gh.'
    } elseif ($r.Output -match 'no attestations found|verification failed|failed to verify') {
        throw "$($r.Output)`n$Asset was not built by GitHub for $Repo (gh attestation verify failed): nothing was installed."
    } else {
        Write-Host 'Build provenance not checked: gh could not check it (the checksum is verified).'
        Write-Host (($r.Output -split "`r?`n" | ForEach-Object { "  $_" }) -join "`n")
    }
}

# Moves a file, waiting up to 10 seconds while another program has it open:
# an antivirus often scans an executable that has just run.
function Move-BusyFile([string]$From, [string]$To) {
    $deadline = [DateTime]::UtcNow.AddSeconds(10)
    while ($true) {
        try {
            Move-Item -Force $From $To -ErrorAction Stop
            return
        } catch {
            # 0x80070020: ERROR_SHARING_VIOLATION
            if ($_.Exception.HResult -ne -2147024864 -or [DateTime]::UtcNow -gt $deadline) { throw }
        }
        Start-Sleep -Milliseconds 100
    }
}

function Install-Fic {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue'
    try {
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    } catch { }

    $repo = '16bitsrl/fattureincloud-cli'
    $base = if ($env:FIC_DOWNLOAD_BASE) { $env:FIC_DOWNLOAD_BASE.TrimEnd('/') } else { "https://github.com/$repo/releases" }
    if ($base -notmatch '^https://' -and $base -notmatch '^http://(127\.0\.0\.1|localhost)[:/]') {
        throw 'FIC_DOWNLOAD_BASE must be an https:// URL'
    }

    $machine = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $arch = switch ($machine) {
        'AMD64' { 'amd64' }
        'ARM64' { 'arm64' }
        default { throw "Unsupported architecture: $machine. See https://github.com/$repo/releases" }
    }

    $version = "$env:FIC_VERSION".Trim().TrimStart('v')
    if (-not $version) {
        # The latest release, from the redirect of /releases/latest (no API rate limit).
        $request = [Net.HttpWebRequest]::Create("$base/latest")
        $request.AllowAutoRedirect = $false
        $request.UserAgent = 'fic-installer'
        $response = $request.GetResponse()
        $location = $response.Headers['Location']
        $response.Close()
        if ($location -notmatch '/releases/tag/(.+)$') {
            throw "Could not find the latest release at $base/latest; set FIC_VERSION to choose one."
        }
        $version = $Matches[1].TrimStart('v')
    }
    if ($version -notmatch '^[0-9A-Za-z.-]+$') { throw "Invalid version: $version" }

    # fic 1.x was published as raw binaries with other names.
    $legacy = $version -match '^[01]\.'
    $asset = if ($legacy) { 'fic-windows-x86_64.exe' } else { "fic_windows_$arch.zip" }

    $installDir = if ($env:FIC_INSTALL_DIR) { $env:FIC_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'fic\bin' }
    $target = Join-Path $installDir 'fic.exe'
    $old = Join-Path $installDir '.fic-old'
    $tmp = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid())
    $staged = $null
    New-Item -ItemType Directory -Path $tmp | Out-Null

    try {
        $url = "$base/download/v$version"
        Write-Host "Downloading fic $version ($asset)..."
        try {
            Invoke-WebRequest -UseBasicParsing -Uri "$url/checksums.txt" -OutFile (Join-Path $tmp 'checksums.txt')
        } catch {
            throw "fic $version was not found. See the releases: https://github.com/$repo/releases"
        }
        try {
            Invoke-WebRequest -UseBasicParsing -Uri "$url/$asset" -OutFile (Join-Path $tmp $asset)
        } catch {
            throw "fic $version has no download for windows/$arch ($asset). See https://github.com/$repo/releases"
        }

        $expected = $null
        foreach ($line in Get-Content (Join-Path $tmp 'checksums.txt')) {
            $parts = $line.Trim() -split '\s+'
            if ($parts.Count -eq 2 -and $parts[1].TrimStart('*') -eq $asset) { $expected = $parts[0].ToLower() }
        }
        if (-not $expected) { throw "checksums.txt has no entry for $asset" }
        $actual = (Get-FileHash (Join-Path $tmp $asset) -Algorithm SHA256).Hash.ToLower()
        if ($actual -ne $expected) { throw 'The download does not match its checksum: nothing was installed.' }
        Write-Host 'Checksum verified.'

        # Releases before 2.0 have no attestations, nor has a test server.
        if ((-not $env:FIC_DOWNLOAD_BASE -or $env:FIC_TEST_PROVENANCE -eq '1') -and -not $legacy -and (Get-Command gh -ErrorAction SilentlyContinue)) {
            if (Test-Program 'gh' @('auth', 'status')) {
                Test-Provenance (Join-Path $tmp $asset) $asset $repo
            }
        }

        if ($legacy) {
            $binary = (Join-Path $tmp $asset)
        } else {
            Add-Type -AssemblyName System.IO.Compression.FileSystem
            $zip = [IO.Compression.ZipFile]::OpenRead((Join-Path $tmp $asset))
            try {
                $entry = $zip.Entries | Where-Object { $_.FullName -eq 'fic.exe' } | Select-Object -First 1
                if (-not $entry) { throw 'The archive does not contain fic.exe.' }
                $binary = (Join-Path $tmp 'fic.exe')
                [IO.Compression.ZipFileExtensions]::ExtractToFile($entry, $binary)
            } finally {
                $zip.Dispose()
            }
        }

        New-Item -ItemType Directory -Force -Path $installDir | Out-Null
        $staged = Join-Path $installDir (".fic-new-" + [Guid]::NewGuid() + '.exe')
        Copy-Item $binary $staged
        if ($IsWindows -eq $false) { & chmod 755 $staged }  # pwsh on macOS/Linux (tests)
        $reported = (& $staged --version | Out-String).Trim()
        if (-not $legacy -and $reported -ne "fic $version") {
            throw "The downloaded fic did not start correctly ($reported): nothing was installed."
        }

        # A running fic.exe cannot be overwritten but can be renamed: park it
        # as .fic-old (fic deletes it on its next start) and put it back if
        # the move fails.
        Remove-Item -Force $old -ErrorAction SilentlyContinue
        $parked = $false
        if (Test-Path $target) {
            Move-BusyFile $target $old
            $parked = $true
        }
        try {
            Move-BusyFile $staged $target
            $staged = $null
        } catch {
            if ($parked) { Move-BusyFile $old $target }
            throw
        }
        if ($parked) { Remove-Item -Force $old -ErrorAction SilentlyContinue }
    } finally {
        if ($staged) { Remove-Item -Force $staged -ErrorAction SilentlyContinue }
        Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
    }

    $installed = (& $target --version | Out-String).Trim()
    Write-Host "Installed $installed to $target"

    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    if ($IsWindows -ne $false -and ((("$userPath" -split ';') | Where-Object { $_ }) -notcontains $installDir)) {
        $newPath = if ($userPath) { "$installDir;$userPath" } else { $installDir }
        [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
        Write-Host "Added $installDir to your user PATH (open a new terminal to pick it up)."
    }
    if ((($env:Path -split [IO.Path]::PathSeparator) | Where-Object { $_ }) -notcontains $installDir) {
        $env:Path = "$installDir$([IO.Path]::PathSeparator)$env:Path"
    }

    # Other fic copies on the PATH (Composer, the 1.x download) shadow or
    # confuse the new one: say how to remove them.
    foreach ($cmd in Get-Command fic -All -CommandType Application -ErrorAction SilentlyContinue) {
        $path = $cmd.Source
        if ([IO.Path]::GetFullPath($path) -eq [IO.Path]::GetFullPath($target)) { continue }
        $how = if ($path -match '[\\/](vendor[\\/]bin|Composer)[\\/]') { "composer global remove $repo" } else { "Remove-Item `"$path`"" }
        Write-Host ''
        Write-Host "Found another fic at $path. Remove it so the new fic is the one you run:"
        Write-Host "  $how"
    }

    Write-Host ''
    Write-Host 'Next: fic auth login    # sign in with your Fatture in Cloud account'
    Write-Host '      fic               # status and the main commands'
}

Install-Fic
