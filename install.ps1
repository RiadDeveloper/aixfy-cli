# install.ps1 -- install AIXFY (Windows), per-user, no admin.
# NOTE: this file is pure ASCII with NO BOM, so irm | iex works on Windows PowerShell 5.1 (a BOM breaks it) and PS 5.1 reads it identically as ANSI or UTF-8 - do not add non-ASCII chars or a BOM.
#
# What it installs, and where:
#   $env:USERPROFILE\.aixfy   (or $env:AIXFY_INSTALL / -InstallDir)
#     aixfy.exe               the binary
#     icon.png                the default extension icon shipped with aixfy
#     platform\               the bundled compile SDK (android-<level>\android.jar)
#     runtime\                the App Inventor runtime jars (AndroidRuntime.jar, ...)
#     compilers\              the Kotlin + Xtend compilers
#     optimizers\             ProGuard + R8/D8
#     tools\                  processor, desugar, relocator, Gradle launcher, ...
#   The binary and the tool dirs sit side by side in ONE directory,
#   exactly like the portable dist\ folder (package.bat). That is
#   deliberate: aixfy locates the tool tree next to its own
#   executable, so a bin\ + sibling tool-dirs layout would not work
#   without changing the resolution. PATH points at the install root
#   itself.
#
# User data lives in the install root too (portable mode: the tool
# treats the executable's directory as its home), and is never
# touched here:
#   <install root>\dependencies\      downloaded extension dependencies
#   <install root>\cache\              CacheBox indexes
#   <install root>\icon.png           the user's own default icon -- the
#     installer only writes this file when it does not exist yet
#   <install root>\temp\              upgrade staging
#   A legacy non-portable install (binary somewhere else, no tool
#   tree next to it) keeps the same files under the per-user data dir
#   instead (%APPDATA%\aixfy).
#   Gradle keeps its own module cache in $env:USERPROFILE\.aixfy-gradle.
#   See docs/INSTALL.md for the full layout.
#
# Usage (PowerShell):
#   irm https://raw.githubusercontent.com/RiadDeveloper/aixfy-cli/main/install.ps1 | iex
#   .\install.ps1 [-InstallDir DIR] [-Version vX.Y.Z] [-FromDir dist\]
#                 [-NoPathUpdate] [-Force]
#   Double-click install.bat instead if PowerShell's execution policy
#   blocks running .ps1 files (it runs this script with -ExecutionPolicy
#   Bypass for this one invocation only).
#
#   -FromDir DIR    install from a local dist\ tree (aixfy.exe + tool dirs) --
#                   no download. Used for local testing: build with
#                   package.bat, then .\install.ps1 -FromDir dist\
#   -Version vX.Y.Z install that release (default: latest available release).
#   -NoPathUpdate   do not touch the user PATH; print the manual step.
#   -Force          install even if a checksum file is missing.
#   $env:AIXFY_INSTALL  install location (overrides the default).
#   $env:GITHUB_TOKEN   token for the private repo (release downloads).
#
# PATH handling (follows Deno/Bun/Flyctl): the install dir is appended
# to the USER PATH (HKCU\Environment, never the machine PATH -- no
# admin), skipped when already present (case-insensitive), applied to
# the current session too, and a WM_SETTINGCHANGE broadcast tells
# other programs. New terminals still need to be opened. No prompt:
# use -NoPathUpdate to opt out.
#
# The installer NEVER installs a JDK. If javac is missing it says so
# and tells you where to get one (Adoptium Temurin 17+); aixfy needs
# your own JDK to build. Run `aixfy doctor` after installing a JDK.
[CmdletBinding()]
param(
    [string]$InstallDir = "",
    [string]$Version = "",
    [string]$FromDir = "",
    [switch]$NoPathUpdate,
    [switch]$Force
)

$ErrorActionPreference = "Stop"
$Repo = "RiadDeveloper/aixfy-cli"
$MirrorRepo = "RiadDeveloper/aixfy-cli-go"

# Ensure TLS 1.2+ is enabled on Windows PowerShell 5.1 so GitHub API
# and asset downloads never fail with SSL/TLS negotiation errors.
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
    # Ignore on platforms/runtimes where SecurityProtocol is managed automatically.
}

if (-not $InstallDir) {
    if ($env:AIXFY_INSTALL) { $InstallDir = $env:AIXFY_INSTALL }
    else { $InstallDir = Join-Path $env:USERPROFILE ".aixfy" }
}
$InstallDir = $InstallDir.TrimEnd('\', '/')

function Write-Step {
    param([int]$Number, [int]$Total, [string]$Title)
    Write-Host ""
    Write-Host "[$Number/$Total] $Title" -ForegroundColor Cyan
}

function Write-Info {
    param([string]$Message)
    Write-Host "  $Message"
}

function Write-Ok {
    param([string]$Message)
    Write-Host "  [OK] $Message" -ForegroundColor Green
}

function Write-Warn {
    param([string]$Message)
    Write-Host "  [!] $Message" -ForegroundColor Yellow
}

function Get-ApiHeaders {
    $h = @{
        Accept       = "application/vnd.github+json"
        "User-Agent" = "aixfy-installer"
    }
    if ($env:GITHUB_TOKEN) { $h["Authorization"] = "token $($env:GITHUB_TOKEN)" }
    return $h
}

function Get-AssetHeaders {
    $h = @{
        Accept       = "application/octet-stream"
        "User-Agent" = "aixfy-installer"
    }
    if ($env:GITHUB_TOKEN) { $h["Authorization"] = "token $($env:GITHUB_TOKEN)" }
    return $h
}

function Download-FileWithProgress {
    param(
        [string]$Uri,
        [string]$OutFile,
        [string]$Label,
        [hashtable]$Headers
    )
    $req = [System.Net.HttpWebRequest]::Create($Uri)
    $req.Method = "GET"
    $req.AllowAutoRedirect = $true
    $req.UserAgent = "aixfy-installer"
    if ($Headers) {
        foreach ($k in $Headers.Keys) {
            if ($k -eq "Accept") { $req.Accept = $Headers[$k] }
            elseif ($k -eq "User-Agent") { $req.UserAgent = $Headers[$k] }
            else { $req.Headers[$k] = $Headers[$k] }
        }
    }

    $resp = $null
    $stream = $null
    $outStream = $null
    try {
        $resp = $req.GetResponse()
        $totalBytes = $resp.ContentLength
        $stream = $resp.GetResponseStream()
        $outStream = [System.IO.File]::Create($OutFile)

        $buffer = New-Object byte[] 65536
        [long]$downloaded = 0
        $sw = [System.Diagnostics.Stopwatch]::StartNew()
        $lastUpdateMs = -200
        $barWidth = 24
        $isInteractive = [Environment]::UserInteractive -and (-not [Console]::IsOutputRedirected)

        if ($totalBytes -gt 0) {
            $totalMB = $totalBytes / 1MB
            Write-Info ("Downloading {0} ({1:N2} MB) ..." -f $Label, $totalMB)
        } else {
            Write-Info "Downloading $Label ..."
        }

        while (($read = $stream.Read($buffer, 0, $buffer.Length)) -gt 0) {
            $outStream.Write($buffer, 0, $read)
            $downloaded += $read
            $elapsedMs = $sw.ElapsedMilliseconds
            if (($elapsedMs - $lastUpdateMs) -ge 150) {
                $lastUpdateMs = $elapsedMs
                $elapsedSec = [Math]::Max($sw.Elapsed.TotalSeconds, 0.001)
                $mbDone = $downloaded / 1MB
                $speedMBps = $mbDone / $elapsedSec

                if ($totalBytes -gt 0) {
                    $mbTotal = $totalBytes / 1MB
                    $pct = [Math]::Min(100.0, ($downloaded * 100.0) / $totalBytes)
                    $filled = [int][Math]::Floor(($pct / 100.0) * $barWidth)
                    $empty = $barWidth - $filled
                    $bar = ("#" * $filled) + ("-" * $empty)
                    $statusText = ("{0:N2} / {1:N2} MB | {2:N2} MB/s" -f $mbDone, $mbTotal, $speedMBps)
                    Write-Progress -Activity "Downloading $Label" -Status $statusText -PercentComplete ([int]$pct)
                    if ($isInteractive) {
                        $line = ("  [{0}] {1,5:N1}% | {2}" -f $bar, $pct, $statusText)
                        Write-Host -NoNewline ("`r{0,-76}" -f $line)
                    }
                } else {
                    $statusText = ("{0:N2} MB | {1:N2} MB/s" -f $mbDone, $speedMBps)
                    Write-Progress -Activity "Downloading $Label" -Status $statusText
                    if ($isInteractive) {
                        $line = ("  [downloading] {0}" -f $statusText)
                        Write-Host -NoNewline ("`r{0,-76}" -f $line)
                    }
                }
            }
        }

        $sw.Stop()
        $elapsedSec = [Math]::Max($sw.Elapsed.TotalSeconds, 0.001)
        $mbDone = $downloaded / 1MB
        $avgSpeed = $mbDone / $elapsedSec
        Write-Progress -Activity "Downloading $Label" -Completed

        if ($totalBytes -gt 0) {
            $mbTotal = $totalBytes / 1MB
            $bar = "#" * $barWidth
            $finalLine = ("  [{0}] 100.0% | {1:N2} / {2:N2} MB | {3:N2} MB/s" -f $bar, $mbDone, $mbTotal, $avgSpeed)
        } else {
            $finalLine = ("  [done] {0:N2} MB | {1:N2} MB/s" -f $mbDone, $avgSpeed)
        }
        if ($isInteractive) {
            Write-Host ("`r{0,-76}" -f $finalLine)
        } else {
            Write-Host $finalLine
        }
    } finally {
        if ($outStream) { $outStream.Dispose() }
        if ($stream) { $stream.Dispose() }
        if ($resp) { $resp.Close() }
    }
}

function Test-Checksum {
    param([string]$File, [string]$Expected, [string]$Label)
    if (-not $Expected) {
        if ($Force) {
            Write-Warn "No checksum for $Label -- installing UNVERIFIED because -Force was given."
            return
        }
        throw "No checksum found for $Label -- refusing to install an unverified download. Re-run with -Force to install it anyway."
    }
    $actual = (Get-FileHash -Algorithm SHA256 -Path $File).Hash
    if ($actual -ne $Expected.Trim().ToUpper()) {
        throw "SHA-256 mismatch for ${Label}: expected $Expected, got $actual."
    }
    Write-Ok "Verified SHA-256 checksum for $Label"
}

function Get-LatestTagFromWeb {
    param([string]$RepoName)
    try {
        $req = [System.Net.HttpWebRequest]::Create("https://github.com/$RepoName/releases/latest")
        $req.Method = "HEAD"
        $req.AllowAutoRedirect = $false
        $req.UserAgent = "aixfy-installer"
        $resp = $req.GetResponse()
        $loc = $resp.Headers["Location"]
        $resp.Close()
        if ($loc -and ($loc -match '/releases/tag/([^/?#]+)$')) {
            return $Matches[1]
        }
    } catch {
        # Some proxies or .NET configs throw on 3xx or treat HEAD differently; try GET with AutoRedirect.
        try {
            $req = [System.Net.HttpWebRequest]::Create("https://github.com/$RepoName/releases/latest")
            $req.Method = "GET"
            $req.AllowAutoRedirect = $true
            $req.UserAgent = "aixfy-installer"
            $resp = $req.GetResponse()
            $finalUri = $resp.ResponseUri.AbsoluteUri
            $resp.Close()
            if ($finalUri -and ($finalUri -match '/releases/tag/([^/?#]+)$')) {
                return $Matches[1]
            }
        } catch {
            return $null
        }
    }
    return $null
}

function Get-ReleaseFromApi {
    param([string]$RepoName, [string]$Tag)
    $headers = Get-ApiHeaders
    if ($Tag) {
        try {
            return Invoke-RestMethod -Uri "https://api.github.com/repos/$RepoName/releases/tags/$Tag" -Headers $headers -UseBasicParsing
        } catch {
            return $null
        }
    }
    # Always try /releases/latest first; if unavailable (e.g. only prereleases exist),
    # fall back to the most recent non-draft release from /releases.
    try {
        $latest = Invoke-RestMethod -Uri "https://api.github.com/repos/$RepoName/releases/latest" -Headers $headers -UseBasicParsing
        if ($latest -and $latest.tag_name) { return $latest }
    } catch {
        # Fall through to /releases list.
    }
    try {
        $list = Invoke-RestMethod -Uri "https://api.github.com/repos/$RepoName/releases?per_page=5" -Headers $headers -UseBasicParsing
        return ($list | Where-Object { -not $_.draft } | Select-Object -First 1)
    } catch {
        return $null
    }
}

# ==============================================================================
# Header
# ==============================================================================
Write-Host ""
Write-Host "============================================================" -ForegroundColor DarkCyan
Write-Host "  AIXFY CLI Installer (Windows)" -ForegroundColor White
Write-Host "============================================================" -ForegroundColor DarkCyan
Write-Info "Install directory : $InstallDir"

# ==============================================================================
# Step 1: Check environment & prepare staging
# ==============================================================================
$TotalSteps = 6
Write-Step 1 $TotalSteps "Checking environment & preparing staging"

$os = "windows"
# Under 32-bit (WOW64) PowerShell on ARM64 Windows,
# PROCESSOR_ARCHITECTURE reports x86 -- the real architecture
# is in PROCESSOR_ARCHITEW6432, which is only set under WOW64.
# Check it first, or the installer silently downloads the
# x86_64 build (which only runs emulated) on ARM64 machines.
$procArch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
$arch = if ([Environment]::Is64BitOperatingSystem) {
    if ($procArch -eq "ARM64") { "arm64" } else { "x86_64" }
} else {
    throw "32-bit Windows is not supported -- no AIXFY release for it."
}
Write-Ok "Detected OS: $os ($arch)"

# Stage next to the install root (same volume, so moves are cheap)
# and remove any leftover stage from an interrupted run.
$Stage = "$InstallDir.tmp"
if (Test-Path $Stage) { Remove-Item $Stage -Recurse -Force }
New-Item -ItemType Directory -Path $Stage | Out-Null
Write-Ok "Staging directory ready: $Stage"

# ==============================================================================
# Step 2: Resolve release (or local -FromDir)
# ==============================================================================
if ($FromDir) {
    Write-Step 2 $TotalSteps "Preparing local installation from $FromDir"
    $exe = Join-Path $FromDir "aixfy.exe"
    if (-not (Test-Path $exe)) {
        throw "$exe not found -- -FromDir needs a dist\ tree (run package.bat first, or point at one)."
    }
    $missingDirs = @("platform", "runtime", "compilers", "optimizers", "tools") | Where-Object { -not (Test-Path (Join-Path $FromDir $_)) }
    if ($missingDirs) {
        throw "Missing tool dirs under ${FromDir}: $($missingDirs -join ', ') -- -FromDir needs a dist\ tree with the full tool tree."
    }

    Write-Step 3 $TotalSteps "Copying local distribution into staging"
    Copy-Item $exe (Join-Path $Stage "aixfy.exe")
    foreach ($toolDir in @("platform", "runtime", "compilers", "optimizers", "tools")) {
        $src = Join-Path $FromDir $toolDir
        if (Test-Path $src) { Copy-Item $src (Join-Path $Stage $toolDir) -Recurse }
    }
    $icon = Join-Path $FromDir "icon.png"
    if (Test-Path $icon) { Copy-Item $icon (Join-Path $Stage "icon.png") }
    $Version = "local"
    Write-Ok "Staged local build from $FromDir"
} else {
    Write-Step 2 $TotalSteps "Resolving release from GitHub"
    $activeRepo = $Repo
    $useApi = [bool]$env:GITHUB_TOKEN
    $release = $null

    if (-not $Version) {
        Write-Info "Fetching latest available release from $Repo ..."
        if ($useApi) {
            $release = Get-ReleaseFromApi $Repo ""
            if (-not $release) {
                Write-Warn "Primary repo unavailable; trying mirror $MirrorRepo ..."
                $activeRepo = $MirrorRepo
                $release = Get-ReleaseFromApi $MirrorRepo ""
            }
            if ($release) { $Version = $release.tag_name }
        } else {
            # Public repo: resolve via web redirect (never hits GitHub's 60 req/hr API rate limit).
            $Version = Get-LatestTagFromWeb $Repo
            if (-not $Version) {
                Write-Warn "Primary repo unavailable; trying mirror $MirrorRepo ..."
                $activeRepo = $MirrorRepo
                $Version = Get-LatestTagFromWeb $MirrorRepo
            }
            if (-not $Version) {
                $activeRepo = $Repo
                $release = Get-ReleaseFromApi $Repo ""
                if (-not $release) {
                    $activeRepo = $MirrorRepo
                    $release = Get-ReleaseFromApi $MirrorRepo ""
                }
                if ($release) { $Version = $release.tag_name }
            }
        }
        if (-not $Version) {
            throw "Could not determine the latest release (if the repo is private, set `$env:GITHUB_TOKEN)."
        }
        Write-Ok "Latest release resolved: $Version (from $activeRepo)"
    } else {
        Write-Info "Using specified release $Version ..."
        if ($useApi) {
            $release = Get-ReleaseFromApi $Repo $Version
            if (-not $release) {
                Write-Warn "Primary repo unavailable; trying mirror $MirrorRepo ..."
                $activeRepo = $MirrorRepo
                $release = Get-ReleaseFromApi $MirrorRepo $Version
            }
            if (-not $release) {
                throw "Could not fetch release $Version (if the repo is private, set `$env:GITHUB_TOKEN)."
            }
        }
        Write-Ok "Release resolved: $Version"
    }

    $archive = "AIXFY-$arch-$os.zip"
    $toolsArchive = "AIXFY-tools-$Version.zip"

    if ($release) {
        $binAsset = $release.assets | Where-Object { $_.name -eq $archive } | Select-Object -First 1
        $binSumAsset = $release.assets | Where-Object { $_.name -eq "$archive.sha256" } | Select-Object -First 1
        $toolsAsset = $release.assets | Where-Object { $_.name -eq $toolsArchive } | Select-Object -First 1
        $toolsSumAsset = $release.assets | Where-Object { $_.name -eq "$toolsArchive.sha256" } | Select-Object -First 1
        if (-not $binAsset) { throw "Release $Version has no $archive asset." }
        if (-not $toolsAsset) { throw "Release $Version has no $toolsArchive asset -- a fresh install needs the full tool tree, not just the binary." }
        $binUrl = $binAsset.url
        $binSumUrl = if ($binSumAsset) { $binSumAsset.url } else { "" }
        $toolsUrl = $toolsAsset.url
        $toolsSumUrl = if ($toolsSumAsset) { $toolsSumAsset.url } else { "" }
    } else {
        $baseUrl = "https://github.com/$activeRepo/releases/download/$Version"
        $binUrl = "$baseUrl/$archive"
        $binSumUrl = "$baseUrl/$archive.sha256"
        $toolsUrl = "$baseUrl/$toolsArchive"
        $toolsSumUrl = "$baseUrl/$toolsArchive.sha256"
    }

    # ==========================================================================
    # Step 3: Download & verify release archives
    # ==========================================================================
    Write-Step 3 $TotalSteps "Downloading & verifying release archives ($Version)"
    $assetHeaders = Get-AssetHeaders

    Download-FileWithProgress -Uri $binUrl -OutFile (Join-Path $Stage $archive) -Label $archive -Headers $assetHeaders
    $binSum = ""
    if ($binSumUrl) {
        try {
            Invoke-WebRequest -Uri $binSumUrl -Headers $assetHeaders -UseBasicParsing -OutFile (Join-Path $Stage "$archive.sha256")
            $binSum = ((Get-Content (Join-Path $Stage "$archive.sha256") -TotalCount 1) -split '\s+')[0]
        } catch {
            $binSum = ""
        }
    }
    Test-Checksum -File (Join-Path $Stage $archive) -Expected $binSum -Label $archive

    Download-FileWithProgress -Uri $toolsUrl -OutFile (Join-Path $Stage $toolsArchive) -Label $toolsArchive -Headers $assetHeaders
    $toolsSum = ""
    if ($toolsSumUrl) {
        try {
            Invoke-WebRequest -Uri $toolsSumUrl -Headers $assetHeaders -UseBasicParsing -OutFile (Join-Path $Stage "$toolsArchive.sha256")
            $toolsSum = ((Get-Content (Join-Path $Stage "$toolsArchive.sha256") -TotalCount 1) -split '\s+')[0]
        } catch {
            $toolsSum = ""
        }
    }
    Test-Checksum -File (Join-Path $Stage $toolsArchive) -Expected $toolsSum -Label $toolsArchive

    Write-Info "Extracting $archive ..."
    Expand-Archive -Path (Join-Path $Stage $archive) -DestinationPath (Join-Path $Stage "bin-extract") -Force
    Write-Info "Extracting $toolsArchive ..."
    # The tools archive holds the tool dirs at its top level
    # (platform\, runtime\, compilers\, optimizers\, tools\).
    Expand-Archive -Path (Join-Path $Stage $toolsArchive) -DestinationPath $Stage -Force
    Move-Item (Join-Path $Stage "bin-extract\aixfy.exe") (Join-Path $Stage "aixfy.exe")
    Remove-Item (Join-Path $Stage "bin-extract") -Recurse -Force
    Remove-Item (Join-Path $Stage $archive), (Join-Path $Stage $toolsArchive) -Force
    Write-Ok "Archives extracted"
}

# ==============================================================================
# Step 4: Install files into target directory
# ==============================================================================
Write-Step 4 $TotalSteps "Installing files to $InstallDir"

# Only the distribution's own files are replaced (binary, icon.png, and the
# managed tool dirs); anything else under the install root is left alone --
# including dependencies/, repository/, and cache/ (user data).
if (-not (Test-Path $InstallDir)) { New-Item -ItemType Directory -Path $InstallDir | Out-Null }

# Copy to a temp name and rename over the old binary: Copy-Item truncates
# the destination in place, so replacing a binary that is currently running
# fails or corrupts it mid-write.
$newExe = Join-Path $InstallDir "aixfy.exe.new"
Copy-Item (Join-Path $Stage "aixfy.exe") $newExe -Force
try {
    Move-Item $newExe (Join-Path $InstallDir "aixfy.exe") -Force
} catch {
    Remove-Item $newExe -Force -ErrorAction SilentlyContinue
    throw "Could not replace aixfy.exe -- is another aixfy process running? Close it and run the installer again. ($($_.Exception.Message))"
}

# Preserve user's own default icon.png if it already exists.
$stageIcon = Join-Path $Stage "icon.png"
if ((Test-Path $stageIcon) -and (-not (Test-Path (Join-Path $InstallDir "icon.png")))) {
    Copy-Item $stageIcon (Join-Path $InstallDir "icon.png") -Force
}

foreach ($sub in @("platform", "runtime", "compilers", "optimizers", "tools")) {
    $target = Join-Path $InstallDir $sub
    $source = Join-Path $Stage $sub
    if (Test-Path $source) {
        $newTarget = "$target.new"
        $oldTarget = "$target.old"
        if (Test-Path $newTarget) { Remove-Item $newTarget -Recurse -Force }
        if (Test-Path $oldTarget) { Remove-Item $oldTarget -Recurse -Force }
        try {
            Copy-Item $source $newTarget -Recurse
        } catch {
            if (Test-Path $newTarget) { Remove-Item $newTarget -Recurse -Force }
            throw
        }
        if (Test-Path $target) { Move-Item $target $oldTarget }
        try {
            Move-Item $newTarget $target
        } catch {
            if (Test-Path $oldTarget) { Move-Item $oldTarget $target }
            throw
        }
        if (Test-Path $oldTarget) { Remove-Item $oldTarget -Recurse -Force }
    }
}

# Verify the install actually landed: a partial copy must fail loudly here.
$missingInstalled = @("platform", "runtime", "compilers", "optimizers", "tools") | Where-Object { -not (Test-Path (Join-Path $InstallDir $_)) }
if (-not (Test-Path (Join-Path $InstallDir "aixfy.exe"))) { $missingInstalled += "aixfy.exe" }
if ($missingInstalled) {
    throw "Install incomplete -- missing under ${InstallDir}: $($missingInstalled -join ', ')."
}
Remove-Item $Stage -Recurse -Force
Write-Ok "Installed AIXFY $Version to $InstallDir"

# ==============================================================================
# Step 5: Configure environment (PATH & JDK check)
# ==============================================================================
Write-Step 5 $TotalSteps "Configuring environment (PATH & JDK)"

$exePath = Join-Path $InstallDir "aixfy.exe"
if (-not $NoPathUpdate) {
    $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
    if (-not $userPath) { $userPath = "" }
    $entries = $userPath -split ';' | Where-Object { $_ }
    $normEntries = $entries | ForEach-Object { $_.TrimEnd('\', '/') }
    if ($normEntries -contains $InstallDir) {
        Write-Ok "PATH already includes $InstallDir"
    } else {
        $newPath = if ($userPath) { "$userPath;$InstallDir" } else { $InstallDir }
        [Environment]::SetEnvironmentVariable("Path", $newPath, "User")
        if ($env:Path -notlike "*$InstallDir*") { $env:Path = "$env:Path;$InstallDir" }
        $sig = @"
using System;
using System.Runtime.InteropServices;
public static class EnvBroadcast {
    [DllImport("user32.dll", SetLastError = true, CharSet = CharSet.Auto)]
    public static extern IntPtr SendMessageTimeout(IntPtr hWnd, uint Msg, UIntPtr wParam, string lParam, uint fuFlags, uint uTimeout, out UIntPtr lpdwResult);
}
"@
        Add-Type -TypeDefinition $sig -ErrorAction SilentlyContinue | Out-Null
        $HWND_BROADCAST = [IntPtr]0xffff
        $WM_SETTINGCHANGE = 0x001A
        $result = [UIntPtr]::Zero
        [void][EnvBroadcast]::SendMessageTimeout($HWND_BROADCAST, $WM_SETTINGCHANGE, [UIntPtr]::Zero, "Environment", 2, 5000, [ref]$result)
        Write-Ok "Added $InstallDir to user PATH (new terminals will pick it up)"
    }
} else {
    Write-Warn "Skipped PATH setup (-NoPathUpdate). Add this directory to your User PATH manually:"
    Write-Info $InstallDir
}

$javac = Get-Command javac -ErrorAction SilentlyContinue
if ($javac) {
    Write-Ok "JDK found: $(javac -version 2>&1)"
} else {
    Write-Warn "No JDK found (javac is not on PATH). aixfy needs a JDK to build extensions."
    Write-Info "Install Adoptium Temurin 17+: https://adoptium.net/temurin/releases"
    Write-Info "Then run: aixfy doctor"
}

# ==============================================================================
# Step 6: Verify installation
# ==============================================================================
Write-Step 6 $TotalSteps "Verifying installation"

& $exePath --help | Out-Null
if ($LASTEXITCODE -ne 0) { throw "$exePath --help failed (exit $LASTEXITCODE)." }
Write-Ok "Verified: $exePath runs"
if ($env:Path -like "*$InstallDir*") {
    aixfy --help | Out-Null
    if ($LASTEXITCODE -eq 0) { Write-Ok "Verified: 'aixfy' works from this shell" }
}

Write-Host ""
Write-Host "============================================================" -ForegroundColor DarkGreen
Write-Host "  AIXFY $Version installed successfully!" -ForegroundColor Green
Write-Host "============================================================" -ForegroundColor DarkGreen
Write-Info "Open a new terminal, then run:"
Write-Info "  aixfy doctor"
Write-Info "  aixfy --help"
Write-Host ""
