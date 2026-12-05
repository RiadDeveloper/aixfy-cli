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
#   irm https://raw.githubusercontent.com/RiadDeveloper/aixfy-cli-go/main/install.ps1 | iex
#   .\install.ps1 [-InstallDir DIR] [-Version vX.Y.Z] [-FromDir dist\]
#                 [-NoPathUpdate] [-Force]
#   Double-click install.bat instead if PowerShell's execution policy
#   blocks running .ps1 files (it runs this script with -ExecutionPolicy
#   Bypass for this one invocation only).
#
#   -FromDir DIR    install from a local dist\ tree (aixfy.exe + tool dirs) --
#                   no download. Used for local testing: build with
#                   package.bat, then .\install.ps1 -FromDir dist\
#   -Version vX.Y.Z (or X.Y.Z) install that release (default: latest release).
#   -NoPathUpdate   do not touch the user PATH; print the manual step.
#   -Force          install even if a checksum file is missing.
#   $env:AIXFY_INSTALL  install location (overrides the default).
#   $env:GH_TOKEN / $env:GITHUB_TOKEN  token for the private repo (release downloads; GH_TOKEN wins).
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
$ProgressPreference = "SilentlyContinue"
$Repo = "RiadDeveloper/aixfy-cli-go"

try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    [Net.ServicePointManager]::DefaultConnectionLimit = 16
    [Net.ServicePointManager]::Expect100Continue = $false
} catch {
}

function Write-Step {
    param([int]$Number, [int]$Total, [string]$Title)
    Write-Host ""
    Write-Host ("[{0}/{1}] {2}" -f $Number, $Total, $Title) -ForegroundColor Cyan
}

function Write-Info {
    param([string]$Message)
    Write-Host "  $Message" -ForegroundColor Gray
}

function Write-Ok {
    param([string]$Message)
    Write-Host "  [OK] $Message" -ForegroundColor Green
}

function Write-Warn {
    param([string]$Message)
    Write-Host "  [!] $Message" -ForegroundColor Yellow
}

if (-not $InstallDir) {
    if ($env:AIXFY_INSTALL) { $InstallDir = $env:AIXFY_INSTALL }
    else { $InstallDir = Join-Path $env:USERPROFILE ".aixfy" }
}
# C3-L4: TrimEnd mangles a drive root: "C:\".TrimEnd('\','/') is
# "C:" -- a drive-relative path, not the drive root -- so the
# install would scatter into whatever the current directory on C:
# happens to be, and "\" trims to the empty string. Only trim when
# the result stays a rooted path: a drive root (C:\) or a bare
# \ / keeps its slash (install.sh keeps "/" the same way), and the
# C3-M1 guard below refuses those spellings anyway. A bare drive
# letter (C:) is drive-relative, not a root, so it fails loudly.
if ($InstallDir -match '^[A-Za-z]:[\\/]$' -or $InstallDir -eq '\' -or $InstallDir -eq '/') {
    # Drive root or bare root: keep the slash (C3-M1 refuses it below).
} elseif ($InstallDir -match '^[A-Za-z]:$') {
    throw "Invalid -InstallDir '$InstallDir' -- give an absolute path like C:\aixfy, not a bare drive letter."
} else {
    $InstallDir = $InstallDir.TrimEnd('\', '/')
    if (-not $InstallDir) {
        throw "Invalid -InstallDir -- give an absolute path like C:\aixfy."
    }
}

# C5-M2: Resolve-LinkPath <path>: resolve every reparse point
# (symlink / junction) on an absolute path, without realpath.
# [IO.Path]::GetFullPath resolves "." / ".." lexically but never
# follows a link, so a junction to $env:TEMP or to
# $env:USERPROFILE used to pass the guard below. This walks the
# path from the full path down to the root looking for a component
# with a LinkType, and replaces it with its target (a relative
# target resolves against the link's parent), then starts over --
# so a link followed by ".." resolves through the link too.
# .Target can be an array (multiple targets); the first wins. A
# link with no readable target is left as-is (Get-Item reports
# LinkType only for real reparse points). A path that keeps
# resolving after 40 hops is a loop and fails loudly.
function Resolve-LinkPath {
    param([string]$Path)
    $resolved = [IO.Path]::GetFullPath($Path)
    for ($i = 0; $i -lt 40; $i++) {
        $p = $resolved
        $found = $null
        while ($p -and $p -ne [IO.Path]::GetPathRoot($p)) {
            $item = Get-Item -LiteralPath $p -Force -ErrorAction SilentlyContinue
            if ($item -and $item.LinkType) { $found = $item; break }
            $p = Split-Path $p -Parent
        }
        if (-not $found) { return $resolved }
        $target = $found.Target
        if (-not $target) { return $resolved }
        if ($target -is [array]) { $target = $target[0] }
        $parent = Split-Path $found.FullName -Parent
        if (-not [IO.Path]::IsPathRooted($target)) { $target = Join-Path $parent $target }
        $rest = $resolved.Substring($found.FullName.Length).TrimStart('\', '/')
        if ($rest) { $resolved = Join-Path $target $rest } else { $resolved = $target }
        $resolved = [IO.Path]::GetFullPath($resolved)
    }
    throw "Could not resolve symlinks in '$Path' -- the path may contain a symlink loop."
}

# C6-L3: Expand-ShortPath expands 8.3 short names
# (C:\PROGRA~1, C:\Users\RIADDE~1\.aixfy) to their long form
# before the guard below compares -- neither
# [IO.Path]::GetFullPath nor Get-Item (used by
# Resolve-LinkPath) expands a short name, so a short-form
# spelling used to pass every refusal (system dir, home
# equality, shared temp) while `aixfy uninstall`
# (normalizePathForCompare in pkg/commands/uninstall.go, which
# expands 8.3 via getLongPath) then refused the install root as
# unsafe. GetLongPathName is the same call getLongPath wraps on
# the Go side. A path that does not exist yet, or any failure,
# keeps its spelling: the guard still compares it, it just
# cannot be expanded.
try {
    Add-Type -TypeDefinition @"
using System;
using System.Runtime.InteropServices;
using System.Text;
public static class AixfyLongPathName {
    [DllImport("kernel32.dll", CharSet = CharSet.Auto, SetLastError = true)]
    private static extern uint GetLongPathName(string lpszShortPath, StringBuilder lpszLongPath, uint cchBuffer);
    public static string Expand(string path) {
        if (string.IsNullOrEmpty(path)) return path;
        var sb = new StringBuilder(260);
        uint n = GetLongPathName(path, sb, (uint)sb.Capacity);
        if (n == 0) return path;
        if (n > sb.Capacity) {
            sb = new StringBuilder((int)n);
            if (GetLongPathName(path, sb, n) == 0) return path;
        }
        return sb.ToString();
    }
}
"@ -ErrorAction Stop
} catch { }
function Expand-ShortPath {
    param([string]$Path)
    try { return [AixfyLongPathName]::Expand($Path) } catch { return $Path }
}

# C3-M1: refuse an install dir `aixfy uninstall` can never remove.
# isSafeToRemove (pkg/commands/uninstall.go) refuses an empty,
# relative, or filesystem-root path, $HOME itself, and any ancestor
# of home -- so installing there would scatter the tool tree into a
# dir the tool can never uninstall. A shared temp dir passes that
# guard, which is worse: a later uninstall would delete the whole
# shared directory. Refuse those here too, before anything is
# staged or downloaded.
$fullInstallDir = Expand-ShortPath (Resolve-LinkPath $InstallDir)
$fullHome = Expand-ShortPath (Resolve-LinkPath $env:USERPROFILE)
$installRoot = [IO.Path]::GetPathRoot($fullInstallDir)
if ((-not [IO.Path]::IsPathRooted($InstallDir)) -or ($fullInstallDir -eq $installRoot) -or ($fullInstallDir -eq $fullHome) -or $fullHome.StartsWith($fullInstallDir.TrimEnd('\', '/') + '\', [StringComparison]::OrdinalIgnoreCase)) {
    throw "Refusing to install into '$InstallDir' -- aixfy uninstall can never remove `$HOME, a filesystem root, or an ancestor of home; pick a directory under your home (the default is `$env:USERPROFILE\.aixfy)."
}
$sharedDirs = @("C:\Temp") + @($env:TEMP, $env:TMP) | Where-Object { $_ }
foreach ($shared in $sharedDirs) {
    # C4-L7: normalise the shared-dir side the same way as the
    # install-dir side -- [IO.Path]::GetFullPath preserves a
    # trailing separator, so a $env:TEMP spelled "C:\Temp\" never
    # matched the TrimEnd'd install dir and the install into the
    # shared temp dir proceeded.
    $sharedFull = (Expand-ShortPath (Resolve-LinkPath $shared)).TrimEnd('\', '/')
    if ($fullInstallDir -eq $sharedFull) {
        throw "Refusing to install into '$InstallDir' -- it is a shared temp directory, and aixfy uninstall would delete everything in it; pick a directory under your home (the default is `$env:USERPROFILE\.aixfy)."
    }
}
# C5-L2: system directories themselves are refused too -- the
# installer is per-user, no admin, yet -InstallDir C:\Windows
# used to scatter the tool tree into C:\Windows, and a later
# `aixfy uninstall` would RemoveAll the whole system tree. Only
# the system dir ITSELF is refused (exact equality, never a
# prefix match): a deliberate install into a subdirectory such
# as C:\Program Files\aixfy stays allowed, and uninstall refuses
# the bare system dirs the same way (isSafeToRemove in
# pkg/commands/uninstall.go).
$systemDirs = @("C:\Windows", "C:\Program Files", "C:\Program Files (x86)", "C:\ProgramData")
foreach ($sys in $systemDirs) {
    $sysFull = (Expand-ShortPath ([IO.Path]::GetFullPath($sys))).TrimEnd('\', '/')
    if ($fullInstallDir -eq $sysFull) {
        throw "Refusing to install into '$InstallDir' -- it is a system directory, and aixfy uninstall would delete everything in it; pick a directory under your home (the default is `$env:USERPROFILE\.aixfy), or a subdirectory of the system dir (e.g. C:\Program Files\aixfy)."
    }
}

# C3-L1: normalise -Version the way `aixfy upgrade --to` does
# (normalizeReleaseTag in pkg/commands/upgrade.go): accept 1.0.0
# and v1.0.0, reject a bare "v" / doubled "v" / non-version shapes
# locally, before any network call. The API 404 for a bare "1.0.0"
# used to misdirect with a token hint -- no token would help,
# because "1.0.0" is not a tag.
if ($Version) {
    $v = $Version.Trim()
    if ($v -match '^[vV]') { $v = $v.Substring(1) }
    if ((-not $v) -or ($v -match '^[vV]') -or ($v -match '[\s/\\]') -or ($v -notmatch '^[0-9]+(\.[0-9]+)*([-+][0-9A-Za-z.-]+)?$')) {
        throw "Invalid version '$Version' -- use a plain version number like 1.0.0."
    }
    $Version = "v$v"
}

# C2-L1: token order matches `aixfy upgrade` (and the gh CLI):
# GH_TOKEN wins over GITHUB_TOKEN.
function Get-GitHubToken {
    if ($env:GH_TOKEN) { return $env:GH_TOKEN }
    return $env:GITHUB_TOKEN
}

function Get-ApiHeaders {
    $h = @{ Accept = "application/vnd.github+json" }
    $token = Get-GitHubToken
    if ($token) { $h["Authorization"] = "token $token" }
    return $h
}

function Get-AssetHeaders {
    $h = @{ Accept = "application/octet-stream" }
    $token = Get-GitHubToken
    if ($token) { $h["Authorization"] = "token $token" }
    return $h
}

function Initialize-AixfyDownloader {
    if ("AixfyDownloader" -as [type]) { return }
    $code = @"
using System;
using System.IO;
using System.Net;
using System.Threading;

public class AixfyDownloadJob {
    public string Name;
    public string Url;
    public string DestPath;
    public long MaxBytes;
    public bool Optional;
    public bool MultiPart;
    public string Token;
    public long TotalBytes;
    public long BytesDownloaded;
    public bool Completed;
    public bool Succeeded;
    public bool NotFound;
    public string ErrorMessage;
    public DateTime StartTime;
    public DateTime EndTime;
    private long _lastSampleBytes;
    private DateTime _lastSampleTime;
    public double CurrentSpeedBps;

    public AixfyDownloadJob() {
        TotalBytes = -1;
        BytesDownloaded = 0;
        Completed = false;
        Succeeded = false;
        NotFound = false;
        MultiPart = true;
    }

    public void UpdateSpeed() {
        DateTime now = DateTime.UtcNow;
        if (_lastSampleTime == DateTime.MinValue) {
            _lastSampleTime = now;
            _lastSampleBytes = Interlocked.Read(ref BytesDownloaded);
            return;
        }
        double dt = (now - _lastSampleTime).TotalSeconds;
        if (dt >= 0.25) {
            long cur = Interlocked.Read(ref BytesDownloaded);
            long delta = cur - _lastSampleBytes;
            if (delta < 0) delta = 0;
            double inst = delta / dt;
            CurrentSpeedBps = (CurrentSpeedBps <= 0) ? inst : (CurrentSpeedBps * 0.6 + inst * 0.4);
            _lastSampleBytes = cur;
            _lastSampleTime = now;
        }
    }
}

public static class AixfyDownloader {
    public static void RunAll(AixfyDownloadJob[] jobs) {
        Thread[] threads = new Thread[jobs.Length];
        for (int i = 0; i < jobs.Length; i++) {
            finalJobStart(jobs, i, threads);
        }
        for (int i = 0; i < threads.Length; i++) {
            if (threads[i] != null) threads[i].Join();
        }
    }

    public static Thread[] StartAll(AixfyDownloadJob[] jobs) {
        Thread[] threads = new Thread[jobs.Length];
        for (int i = 0; i < jobs.Length; i++) {
            finalJobStart(jobs, i, threads);
        }
        return threads;
    }

    private static void finalJobStart(AixfyDownloadJob[] jobs, int idx, Thread[] threads) {
        AixfyDownloadJob job = jobs[idx];
        Thread t = new Thread(new ThreadStart(delegate {
            ExecuteJob(job);
        }));
        t.IsBackground = true;
        threads[idx] = t;
        t.Start();
    }

    private static HttpWebRequest CreateReq(string url, string method, string token, int timeoutMs) {
        HttpWebRequest req = (HttpWebRequest)WebRequest.Create(url);
        req.Method = method;
        req.AllowAutoRedirect = true;
        req.Timeout = timeoutMs;
        req.ReadWriteTimeout = timeoutMs;
        req.UserAgent = "aixfy-installer";
        req.Accept = "application/octet-stream";
        if (!string.IsNullOrEmpty(token)) {
            req.Headers["Authorization"] = "token " + token;
        }
        return req;
    }

    private static void ExecuteJob(AixfyDownloadJob job) {
        job.StartTime = DateTime.UtcNow;
        try {
            long totalLen = -1;
            bool acceptRanges = false;
            string finalUrl = job.Url;
            int timeoutMs = (job.MaxBytes > 20971520) ? 1800000 : 30000;

            if (job.MultiPart && job.MaxBytes > 20971520) {
                try {
                    HttpWebRequest head = CreateReq(job.Url, "HEAD", job.Token, 30000);
                    using (HttpWebResponse resp = (HttpWebResponse)head.GetResponse()) {
                        totalLen = resp.ContentLength;
                        string ar = resp.Headers["Accept-Ranges"];
                        if (!string.IsNullOrEmpty(ar) && ar.IndexOf("bytes", StringComparison.OrdinalIgnoreCase) >= 0) {
                            acceptRanges = true;
                        }
                        if (resp.ResponseUri != null) {
                            finalUrl = resp.ResponseUri.AbsoluteUri;
                        }
                    }
                } catch {
                    totalLen = -1;
                    acceptRanges = false;
                }
            }

            if (totalLen > job.MaxBytes) {
                throw new InvalidOperationException(string.Format("Downloaded {0} is {1} bytes, over the {2}-byte limit.", job.Name, totalLen, job.MaxBytes));
            }

            if (acceptRanges && totalLen > 4194304) {
                job.TotalBytes = totalLen;
                DownloadMultiPart(job, finalUrl, totalLen, 4, timeoutMs);
            } else {
                DownloadSingle(job, timeoutMs);
            }

            job.Succeeded = true;
        } catch (WebException wex) {
            HttpWebResponse hresp = wex.Response as HttpWebResponse;
            if (hresp != null && hresp.StatusCode == HttpStatusCode.NotFound && job.Optional) {
                job.NotFound = true;
                job.Succeeded = true;
            } else {
                job.ErrorMessage = wex.Message;
            }
            try { if (File.Exists(job.DestPath)) File.Delete(job.DestPath); } catch { }
        } catch (Exception ex) {
            job.ErrorMessage = ex.Message;
            try { if (File.Exists(job.DestPath)) File.Delete(job.DestPath); } catch { }
        } finally {
            job.EndTime = DateTime.UtcNow;
            job.Completed = true;
        }
    }

    private static void DownloadMultiPart(AixfyDownloadJob job, string finalUrl, long totalLen, int parts, int timeoutMs) {
        using (FileStream fs = new FileStream(job.DestPath, FileMode.Create, FileAccess.Write, FileShare.ReadWrite)) {
            fs.SetLength(totalLen);
        }
        long chunkSize = totalLen / parts;
        Exception partError = null;
        object errLock = new object();
        Thread[] workers = new Thread[parts];

        for (int p = 0; p < parts; p++) {
            long start = p * chunkSize;
            long end = (p == parts - 1) ? (totalLen - 1) : ((p + 1) * chunkSize - 1);
            int partIdx = p;
            workers[partIdx] = new Thread(new ThreadStart(delegate {
                try {
                    HttpWebRequest req = CreateReq(finalUrl, "GET", null, timeoutMs);
                    req.AddRange(start, end);
                    using (HttpWebResponse resp = (HttpWebResponse)req.GetResponse())
                    using (Stream stream = resp.GetResponseStream())
                    using (FileStream fs = new FileStream(job.DestPath, FileMode.Open, FileAccess.Write, FileShare.ReadWrite)) {
                        fs.Seek(start, SeekOrigin.Begin);
                        byte[] buf = new byte[65536];
                        int read;
                        while ((read = stream.Read(buf, 0, buf.Length)) > 0) {
                            fs.Write(buf, 0, read);
                            long totalNow = Interlocked.Add(ref job.BytesDownloaded, read);
                            if (totalNow > job.MaxBytes) {
                                throw new InvalidOperationException(string.Format("Downloaded {0} exceeded {1}-byte limit.", job.Name, job.MaxBytes));
                            }
                        }
                    }
                } catch (Exception ex) {
                    lock (errLock) {
                        if (partError == null) partError = ex;
                    }
                }
            }));
            workers[partIdx].IsBackground = true;
            workers[partIdx].Start();
        }
        for (int p = 0; p < parts; p++) {
            workers[p].Join();
        }
        if (partError != null) throw partError;
    }

    private static void DownloadSingle(AixfyDownloadJob job, int timeoutMs) {
        HttpWebRequest req = CreateReq(job.Url, "GET", job.Token, timeoutMs);
        using (HttpWebResponse resp = (HttpWebResponse)req.GetResponse()) {
            if (resp.ContentLength > 0) {
                job.TotalBytes = resp.ContentLength;
                if (job.TotalBytes > job.MaxBytes) {
                    throw new InvalidOperationException(string.Format("Downloaded {0} is {1} bytes, over the {2}-byte limit.", job.Name, job.TotalBytes, job.MaxBytes));
                }
            }
            using (Stream stream = resp.GetResponseStream())
            using (FileStream fs = new FileStream(job.DestPath, FileMode.Create, FileAccess.Write, FileShare.None)) {
                byte[] buf = new byte[65536];
                int read;
                while ((read = stream.Read(buf, 0, buf.Length)) > 0) {
                    fs.Write(buf, 0, read);
                    long totalNow = Interlocked.Add(ref job.BytesDownloaded, read);
                    if (totalNow > job.MaxBytes) {
                        throw new InvalidOperationException(string.Format("Downloaded {0} exceeded {1}-byte limit.", job.Name, job.MaxBytes));
                    }
                }
            }
        }
        if (job.TotalBytes <= 0) {
            job.TotalBytes = Interlocked.Read(ref job.BytesDownloaded);
        }
    }
}
"@
    Add-Type -TypeDefinition $code -Language CSharp
}

function Invoke-ParallelDownload {
    param([AixfyDownloadJob[]]$Jobs)
    Initialize-AixfyDownloader
    $threads = [AixfyDownloader]::StartAll($Jobs)
    $displayJobs = @($Jobs | Where-Object { $_.MaxBytes -gt 20971520 })
    if (-not $displayJobs) { $displayJobs = $Jobs }
    $isInteractive = [Environment]::UserInteractive -and (-not [Console]::IsOutputRedirected)
    $barWidth = 22
    $startTop = 0

    if ($isInteractive) {
        Write-Host ("  {0,-28} {1,-29} {2,19} {3,11}" -f "File", "Progress", "Size", "Speed") -ForegroundColor DarkCyan
        Write-Host ("  " + ("-" * 90)) -ForegroundColor DarkGray
        $startTop = [Console]::CursorTop
        foreach ($j in $displayJobs) { Write-Host "" }
    } else {
        Write-Info "Downloading $($Jobs.Count) files in parallel ..."
    }

    while ($true) {
        $allDone = $true
        foreach ($j in $Jobs) {
            $j.UpdateSpeed()
            if (-not $j.Completed) { $allDone = $false }
        }

        if ($isInteractive) {
            try { [Console]::SetCursorPosition(0, $startTop) } catch { }
            foreach ($j in $displayJobs) {
                $doneMB = $j.BytesDownloaded / 1MB
                $speedMB = $j.CurrentSpeedBps / 1MB
                if ($j.Completed -and $j.Succeeded -and ($j.EndTime -gt $j.StartTime)) {
                    $dur = [Math]::Max(($j.EndTime - $j.StartTime).TotalSeconds, 0.001)
                    $speedMB = $doneMB / $dur
                }
                if ($j.TotalBytes -gt 0) {
                    $totMB = $j.TotalBytes / 1MB
                    $pct = [Math]::Min(100.0, ($j.BytesDownloaded * 100.0) / $j.TotalBytes)
                    $filled = [int][Math]::Floor(($pct / 100.0) * $barWidth)
                    $bar = ("#" * $filled) + ("-" * ($barWidth - $filled))
                    $sizeStr = ("{0,6:N2} / {1,6:N2} MB" -f $doneMB, $totMB)
                } else {
                    $pct = 0.0
                    $bar = "-" * $barWidth
                    $sizeStr = ("{0,6:N2} /    -- MB" -f $doneMB)
                }
                $spdStr = ("{0,5:N2} MB/s" -f $speedMB)
                $nameCol = if ($j.Name.Length -gt 28) { $j.Name.Substring(0, 25) + "..." } else { $j.Name }
                $line = ("  {0,-28} [{1}] {2,5:N1}%  {3,19} {4,11}" -f $nameCol, $bar, $pct, $sizeStr, $spdStr)
                $color = if ($j.Completed -and $j.Succeeded) { "Green" } elseif ($j.Completed) { "Red" } elseif ($j.BytesDownloaded -gt 0) { "Cyan" } else { "Yellow" }
                Write-Host ("{0,-94}" -f $line) -ForegroundColor $color
            }
        }

        if ($allDone) { break }
        Start-Sleep -Milliseconds 150
    }

    foreach ($t in $threads) { if ($t) { $t.Join() } }
    if (-not $isInteractive) {
        foreach ($j in $displayJobs) {
            $doneMB = $j.BytesDownloaded / 1MB
            $dur = [Math]::Max(($j.EndTime - $j.StartTime).TotalSeconds, 0.001)
            $spd = $doneMB / $dur
            Write-Ok ("{0}: {1:N2} MB ({2:N2} MB/s)" -f $j.Name, $doneMB, $spd)
        }
    }

    foreach ($j in $Jobs) {
        if (-not $j.Succeeded) {
            throw "Failed to download $($j.Name): $($j.ErrorMessage)"
        }
    }
}

function Test-Checksum {
    param([string]$File, [string]$Expected, [string]$Label)
    if (-not $Expected) {
        if ($Force) {
            Write-Host "Warning: no checksum for $Label -- installing UNVERIFIED because -Force was given."
            return
        }
        throw "No checksum found for $Label -- refusing to install an unverified download. Re-run with -Force to install it anyway."
    }
    $actual = (Get-FileHash -Algorithm SHA256 -Path $File).Hash
    if ($actual -ne $Expected.Trim().ToUpper()) {
        throw "SHA-256 mismatch for ${Label}: expected $Expected, got $actual."
    }
}

function Test-DownloadSize {
    param([string]$File, [long]$MaxBytes, [string]$Label)
    $len = (Get-Item $File).Length
    if ($len -gt $MaxBytes) {
        throw "Downloaded $Label is $len bytes, over the $MaxBytes-byte limit -- refusing to install."
    }
}

# C4-L5: refuse an archive whose total uncompressed size exceeds
# the 1 GiB utils.Unzip cap -- Expand-Archive has no such cap, so
# a zip bomb would expand without bound before anything is
# checked. Sums the entries' uncompressed lengths without
# extracting anything.
function Test-ZipSize {
    param([string]$ZipPath, [string]$Label)
    try { Add-Type -AssemblyName System.IO.Compression.FileSystem -ErrorAction Stop } catch { }
    $zip = [IO.Compression.ZipFile]::OpenRead($ZipPath)
    try {
        $total = 0
        foreach ($entry in $zip.Entries) { $total += $entry.Length }
        if ($total -gt 1073741824) {
            throw "Refusing to extract $Label -- its uncompressed size ($total bytes) exceeds the 1 GiB limit."
        }
    } finally { $zip.Dispose() }
}

# C8R8-02: Test-ValidJarFile -- a jar is a zip archive, so it
# must be non-empty and start with the "PK" zip signature (a
# local-file header PK\x03\x04, or the empty-archive end record
# PK\x05\x06). Cheap and dependency-free: no unzip/jar/JDK at
# install time (a JDK is not guaranteed yet). It closes the
# shapes the -FromDir gate used to miss -- a zero-byte jar from
# an interrupted copy, and a garbage-content jar. It does not
# prove the zip is undamaged past the header; the manifest hash
# check and the R-22 doctor gate below are the deeper checks.
function Test-ValidJarFile {
    param([string]$Path)
    $item = Get-Item $Path -ErrorAction SilentlyContinue
    if (-not $item -or $item.Length -eq 0) { return $false }
    $stream = $null
    try {
        $stream = [System.IO.File]::OpenRead($Path)
        $bytes = New-Object byte[] 2
        $read = $stream.Read($bytes, 0, 2)
        return ($read -eq 2 -and $bytes[0] -eq 0x50 -and $bytes[1] -eq 0x4B)
    } catch {
        return $false
    } finally {
        if ($stream) { $stream.Dispose() }
    }
}

# C8R10-01: Test-DeepValidJarFile -- full zip validity, not just
# the 2-byte "PK" prefix: the whole central directory must parse
# and every entry must read through (reading an entry verifies
# its CRC). A PK-header garbage body passes Test-ValidJarFile, so
# the jars that need this get it in the -FromDir gate, before any
# copy happens. When the .NET zip types cannot load on this host,
# the 2-byte verdict stands and doctor's deep check at the R-22
# gate below is the backstop (C8R11-01) -- doctor deep-checks the
# same jars (every own jar, every runtime\ jar and every bundled
# AAR; see checkToolJars), so a corrupt one of those is still
# refused, just later -- never refuse a good jar for a missing reader.
function Test-DeepValidJarFile {
    param([string]$Path)
    if (-not (Test-ValidJarFile $Path)) { return $false }
    try { Add-Type -AssemblyName System.IO.Compression.FileSystem -ErrorAction Stop } catch { return $true }
    try {
        $zip = [IO.Compression.ZipFile]::OpenRead($Path)
        try {
            foreach ($entry in $zip.Entries) {
                $entryStream = $entry.Open()
                try {
                    $buffer = New-Object byte[] 8192
                    while (($entryStream.Read($buffer, 0, $buffer.Length)) -gt 0) { }
                } finally { $entryStream.Dispose() }
            }
            return $true
        } finally { $zip.Dispose() }
    } catch {
        return $false
    }
}

# C5-L12: Test-NoStageSymlinks refuses a stage holding any
# symlink, mirroring install.sh's check_stage_symlinks (C3-L5) --
# the two installers diverged in policy: install.sh refuses any
# symlinked tool file while install.ps1 silently installed
# whatever the copy/extract produced. On Windows Copy-Item
# -Recurse dereferences symlinks and Expand-Archive extracts a
# symlink entry as a regular file, so the outcome is a stray
# file, not a live link -- but the R-22 gate only hash-checks
# manifest-listed jars, so a stray planted file is never
# hash-checked. Doctor validity-checks the runtime/ jars and
# bundled AARs, so a stray jar with a garbage body is caught,
# but a stray non-jar tool file, or a valid jar with wrong
# content outside the manifest, is never examined. Scan the
# source tree before copying (-FromDir) and
# the stage after extraction (download path).
function Test-NoStageSymlinks {
    param([string]$Path, [string]$Label)
    $links = Get-ChildItem -Path $Path -Recurse -Force -ErrorAction SilentlyContinue | Where-Object { $_.LinkType }
    if ($links) {
        throw "Refusing to install -- $Label contains symlinks, which the installer never installs: $(($links | ForEach-Object { $_.FullName }) -join ', ')"
    }
}

# C4-L6: serialise installs into the same dir (same shape as
# install.sh's mkdir lock, and `aixfy upgrade`'s upgrade.lock).
# Two concurrent runs used to share one $Stage ("$InstallDir.tmp"):
# the second one's startup Remove-Item wiped the first one's
# in-progress download/copy, and the first one's trap deleted the
# stage out from under the second. The lock is a directory next
# to the install root (New-Item is atomic enough here: it fails
# when the directory already exists), holding the owner's pid so
# a lock left by a crashed run can be recognised as stale and
# stolen -- a live owner refuses loudly instead.
$InstallLockDir = "$InstallDir.lock"
$InstallLockOwned = $false
# C8R10-02 rollback state. The previous exe and the previous
# tool dirs are tracked SEPARATELY now -- one flag for both was
# the M8R9-07 shape, and it lied on a mixed-state install dir:
# tool-dirs-without-an-exe left the foreign exe (and the new
# icon) installed while claiming "the previous install has been
# restored", and an exe-without-tool-dirs left the corrupt new
# tool tree under the restored exe with the same message.
# $PreviousBinary is set when this run moved the old exe aside;
# $PreviousToolDirs when it moved any tool dir aside.
# $SwappedToolDirs lists the tool dirs this run actually swapped
# in, and $BackedUpToolDirs the ones among them that had a
# previous copy moved aside -- a dir that was never reached (a
# swap-loop failure partway) still holds the old tree and must be
# left alone, not removed, and a dir already restored by an
# earlier Restore-Install call must not be mistaken for a fresh
# one: the flags, not the .old files, decide what the rollback
# does (the file-level trap calls Restore-Install a second time
# on a rethrown failure).
# C8R11-02: Restore-Install restores a dir in $BackedUpToolDirs
# even when it never reached $SwappedToolDirs (its swap Move-Item
# failed) -- its old tree is in .old, not in place. Only a dir in
# neither list was never reached and is left alone. $SwapStarted says whether the swap has
# started (the new exe is in place): a refusal before the swap
# installed nothing, so nothing is removed then. $IconInstalled
# tracks whether this run installed the shipped icon (only when
# none existed yet).
$PreviousBinary = $false
$PreviousToolDirs = $false
$SwappedToolDirs = @()
$BackedUpToolDirs = @()
$SwapStarted = $false
$IconInstalled = $false
# C5-M1: the pid file carries the pid AND a Unix-epoch timestamp
# (second line), so a live pid on an ancient lock can be
# recognised as a recycled pid (the Go locks' liveLockMaxAge).
# The lock dir's LastWriteTime is the lock's age: a fresh
# empty/missing pid file is a holder that has not written yet,
# not a stale lock.
function Get-InstallLockPid {
    $pidFile = Join-Path $InstallLockDir "pid"
    if (-not (Test-Path $pidFile)) { return $null }
    $first = (Get-Content $pidFile -TotalCount 1 -ErrorAction SilentlyContinue)
    if ($first -match '^\d+$') { return $first }
    return $null
}
function Get-InstallLockAge {
    $dir = Get-Item $InstallLockDir -ErrorAction SilentlyContinue
    if (-not $dir) { return [TimeSpan]::Zero }
    return (Get-Date) - $dir.LastWriteTime
}
function Release-InstallLock {
    if ($InstallLockOwned) {
        if ((Get-InstallLockPid) -eq "$PID") {
            Remove-Item $InstallLockDir -Recurse -Force -ErrorAction SilentlyContinue
        }
        $script:InstallLockOwned = $false
    }
}
# C5-L4: refuse while an upgrade or a build is mutating this
# install. The upgrade lock lives in the install root (the AIXFY
# home dir in portable mode) and the build markers too; a stale
# (dead-pid) lock or marker never blocks the install. This is a
# probe, not a global lock: the upgrade probes the install lock
# the same way, and uninstall refuses while either lock is held --
# but two mutators started at the same instant can still both
# pass their probes, so the probes catch sequential overlap, not
# a simultaneous start (see the contract in install.sh).
$upgradeLock = Join-Path $InstallDir "upgrade.lock"
if (Test-Path $upgradeLock) {
    $upPid = (Get-Content $upgradeLock -TotalCount 1 -ErrorAction SilentlyContinue)
    if ($upPid -match '^\d+$' -and ($null -ne (Get-Process -Id ([int]$upPid) -ErrorAction SilentlyContinue))) {
        # C7-L4: a live pid on a lock older than 7 days is a
        # recycled pid, not a running upgrade -- the same bound
        # the install lock below already applies (and the Go
        # locks' liveLockMaxAge in pkg/commands/buildlock.go).
        # An unreadable age (no item) reads as fresh -- held.
        $upLockItem = Get-Item $upgradeLock -ErrorAction SilentlyContinue
        $upLockAge = if ($upLockItem) { (Get-Date) - $upLockItem.LastWriteTime } else { [TimeSpan]::Zero }
        if ($upLockAge -le (New-TimeSpan -Days 7)) {
            throw "Another aixfy upgrade is already running (lock $upgradeLock, pid $upPid) -- refusing to install while it runs."
        }
    } elseif (-not $upPid -or $upPid -notmatch '^\d+$') {
        # C6-L2: no readable pid -- an upgrade that just created
        # its lock may not have written its pid yet, the exact
        # create-then-write window the install lock's C5-M1 grace
        # (and the sh probe) already covers. A fresh empty lock
        # is HELD; only an empty lock older than the 10 s grace
        # is a torn write from a crashed upgrade. A numeric but
        # dead pid falls through above and proceeds (stale).
        $upLockItem = Get-Item $upgradeLock -ErrorAction SilentlyContinue
        if ($upLockItem -and ((Get-Date) - $upLockItem.LastWriteTime) -lt (New-TimeSpan -Seconds 10)) {
            throw "Another aixfy upgrade is already running or just starting (lock $upgradeLock, no owner pid yet) -- refusing to install while it runs."
        }
    }
}
foreach ($marker in Get-ChildItem -Path (Join-Path $InstallDir "aixfy-build-*.lock") -ErrorAction SilentlyContinue) {
    $mPid = $marker.BaseName -replace '^aixfy-build-', ''
    if ($mPid -match '^\d+$' -and ($null -ne (Get-Process -Id ([int]$mPid) -ErrorAction SilentlyContinue))) {
        # C7-L4: same 7-day recycled-pid bound as the upgrade
        # lock above -- a live pid on a marker older than 7 days
        # is a recycled pid, not a running build.
        if (((Get-Date) - $marker.LastWriteTime) -le (New-TimeSpan -Days 7)) {
            throw "Another aixfy build is already running (marker $($marker.FullName), pid $mPid) -- refusing to install while it runs."
        }
    }
}
$lockParent = Split-Path $InstallDir -Parent
if ($lockParent) { New-Item -ItemType Directory -Path $lockParent -Force | Out-Null }
$lockAttempts = 0
while ($true) {
    try {
        New-Item -ItemType Directory -Path $InstallLockDir -ErrorAction Stop | Out-Null
        Set-Content -Path (Join-Path $InstallLockDir "pid") -Value "$PID`n$([DateTimeOffset]::UtcNow.ToUnixTimeSeconds())" -NoNewline
        $InstallLockOwned = $true
        break
    } catch {
        $lockAttempts++
        $ownerPid = Get-InstallLockPid
        $lockAge = Get-InstallLockAge
        # C5-M1: the lock is a directory, and the owner's pid is
        # written as a SEPARATE step after the New-Item -- so an
        # empty or missing pid file does not mean the lock is
        # stale. A fresh empty lock is HELD (the holder has not
        # written yet); only an empty lock older than the 10 s
        # grace is a torn write from a crashed run. A live pid
        # holds the lock too -- except when the lock is older than
        # 7 days, when the pid is a recycled one (the Go locks'
        # liveLockMaxAge in pkg/commands/buildlock.go).
        if ($ownerPid -and ($null -ne (Get-Process -Id ([int]$ownerPid) -ErrorAction SilentlyContinue))) {
            if ($lockAge -gt (New-TimeSpan -Days 7)) {
                # Stale despite the live pid -- recycled pid; fall
                # through to steal it below.
            } else {
                throw "Another install into '$InstallDir' is already running (lock $InstallLockDir, pid $ownerPid) -- refusing to run two installs into the same directory."
            }
        } elseif (-not $ownerPid) {
            if ($lockAge -lt (New-TimeSpan -Seconds 10)) {
                # Grace: the holder may be about to write its
                # pid. Wait briefly and re-read; only a lock
                # still empty after the grace may be stolen.
                Start-Sleep -Seconds 1
                $ownerPid = Get-InstallLockPid
                if ($ownerPid -and ($null -ne (Get-Process -Id ([int]$ownerPid) -ErrorAction SilentlyContinue))) {
                    throw "Another install into '$InstallDir' is already running (lock $InstallLockDir, pid $ownerPid) -- refusing to run two installs into the same directory."
                }
                if ((-not $ownerPid) -and ((Get-InstallLockAge) -lt (New-TimeSpan -Seconds 10))) {
                    throw "Another install into '$InstallDir' is already running or just starting (lock $InstallLockDir, no owner pid yet) -- refusing to run two installs into the same directory."
                }
            }
            # Still empty and past the grace: a torn write -- steal it.
        }
        if ($lockAttempts -ge 3) {
            throw "Could not acquire the install lock $InstallLockDir -- remove it by hand once you have checked no install is running."
        }
        # Steal: re-read the pid immediately before removing, and
        # only remove the exact content just checked -- a lock
        # that changed hands between the read and the remove must
        # not be deleted out from under its new owner (the Go
        # locks do the same re-read in acquirePidLock).
        $currentPid = Get-InstallLockPid
        if ($currentPid -ne $ownerPid) { continue }
        Remove-Item $InstallLockDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}

# Stage next to the install root (same volume, so moves are cheap)
# and remove any leftover stage from an interrupted run.
$Stage = "$InstallDir.tmp"
if (Test-Path $Stage) { Remove-Item $Stage -Recurse -Force }
New-Item -ItemType Directory -Path $Stage | Out-Null
# FIMP-20: a failed download/install used to leave $Stage (~300 MB)
# behind -- nothing cleaned it up. Remove it on any terminating
# error (break rethrows, so the failure still surfaces); the
# success path removes it explicitly below. The install lock goes
# with it (C4-L6).
trap {
    # C8R4-03: restore the previous install too -- a terminating
    # error after the swap (e.g. the R-22 doctor call on a binary
    # that cannot launch) used to leave the broken new tree in
    # place with the .old backups behind, which the next run
    # refuses outright. Restore-Install is a no-op when nothing
    # was swapped yet (no .old exists), so calling it here is
    # safe for failures before the swap as well. It runs before
    # the lock release so the rollback itself stays under the
    # lock. The Get-Command guard is load-bearing: this trap is
    # defined before Restore-Install, and PowerShell does not
    # hoist function definitions -- a failure before that
    # definition runs would otherwise make the trap itself fail
    # on an unknown command.
    if (Get-Command Restore-Install -ErrorAction SilentlyContinue) { Restore-Install }
    if (Test-Path $Stage) { Remove-Item $Stage -Recurse -Force -ErrorAction SilentlyContinue }
    Release-InstallLock
    break
}

$TotalSteps = 6
Write-Host ""
Write-Host "======================================================================" -ForegroundColor DarkCyan
Write-Host "  AIXFY CLI Installer (Windows)" -ForegroundColor White
Write-Host "======================================================================" -ForegroundColor DarkCyan
Write-Info "Install directory : $InstallDir"
Write-Step 1 $TotalSteps "Preparing environment & staging directory"
Write-Ok "Staging ready: $Stage"

if ($FromDir) {
    Write-Step 2 $TotalSteps "Validating local distribution ($FromDir)"
    # Local install: the dist\ tree package.bat builds (aixfy.exe +
    # tool dirs + icon.png). No download, no version to resolve.
    $exe = Join-Path $FromDir "aixfy.exe"
    if (-not (Test-Path $exe)) {
        throw "$exe not found -- -FromDir needs a dist\ tree (run package.bat first, or point at one)."
    }
    # C8R7-01: existence alone proves nothing -- a zero-byte
    # aixfy.exe, or a symlink to an unrelated program, used to
    # install as a complete success. (The symlink shape is also
    # caught by Test-NoStageSymlinks below, but refuse it here at
    # the gate so the error names the binary.) Refuse both here,
    # before any copy happens.
    $exeItem = Get-Item $exe
    if ($exeItem.LinkType) {
        throw "$exe is a symlink ($($exeItem.LinkType)) -- -FromDir needs the real aixfy.exe binary in the dist\ tree, not a link to another program."
    }
    if ($exeItem.Length -eq 0) {
        throw "$exe is empty (zero bytes) -- -FromDir needs a real aixfy.exe binary in the dist\ tree (run package.bat first, or point at a complete dist\)."
    }
    $missingDirs = @("platform", "runtime", "compilers", "optimizers", "tools") | Where-Object { -not (Test-Path (Join-Path $FromDir $_)) }
    if ($missingDirs) {
        throw "Missing tool dirs under ${FromDir}: $($missingDirs -join ', ') -- -FromDir needs a dist\ tree with the full tool tree."
    }
    # C8R6-01: the gate used to require only the five tool dirs
    # to exist, so a dist\ whose dirs exist but hold no jars
    # installed "successfully" and only failed later at the first
    # build -- the R-22 gate never refuses on a merely missing jar
    # (it says "missing:", not "jar security:"). Require the same
    # smoke-test jars package.bat step 6 checks, so a partial or
    # hand-assembled dist is refused here, before any copy happens.
    # C8R8-02: existence alone still was not enough -- a jar that
    # is present but corrupt (zero bytes, or garbage content)
    # passed the gate and the R-22 gate too (doctor reports it as
    # "is not a valid jar file", which carries neither the "jar
    # security:" nor the "missing:" prefix either filter looks
    # for), and installed as a complete success. Every smoke-test
    # jar must now also be a valid jar file (non-empty, "PK" zip
    # signature), and every jar a glob matches is checked too --
    # runtime\ in full, even though doctor now validity-checks
    # runtime\ jars too (C8R9-01): the gate still refuses before
    # any copy happens.
    $missingJars = @()
    $invalidJars = @()
    # C8R11-01: every gate jar gets the deep check, not just asm/rt
    # (C8R10-01) -- a CRC-corrupt processor, runtime jar or bundled
    # AAR passed the 2-byte check and installed with exit 0.
    foreach ($jar in @("tools/aixfy-processor.jar", "tools/aixfy-desugar.jar", "tools/aixfy-relocator.jar", "tools/aixfy-gradle-9.9.3.jar", "optimizers/r8/d8.jar", "tools/jetifier.jar", "tools/asm-9.11.1.jar", "optimizers/proguard/proguard-7.10.0.jar", "tools/rt.jar", "platform/android-36/android.jar")) {
        $full = Join-Path $FromDir $jar
        if (-not (Test-Path $full)) { $missingJars += $jar }
        elseif ((Get-Item $full).Length -eq 0) { $invalidJars += "$jar (empty)" }
        elseif (-not (Test-ValidJarFile $full)) { $invalidJars += "$jar (not a valid jar file)" }
        elseif (-not (Test-DeepValidJarFile $full)) { $invalidJars += "$jar (not a valid jar file)" }
    }
    # C8R13-01: the category-check jar and the two desugar JDK-libs
    # jars are presence-checked ONLY here -- never validity-checked
    # by this gate. They are the three jars doctor deep-checks but
    # this gate never listed, so a dist missing one installed with
    # exit 0 and doctor failed it afterwards ("missing:", which no
    # R-22 filter matches). Presence is a different check from
    # validity: a present-but-pointer jar, a CRC-corrupt jar, or a
    # garbage jar must still reach the R-22 gate, where doctor's
    # deep check and the R-22 filters catch them -- that is pinned
    # by TestInstallPs1C8R12LfsPointerFilterAndSwapRollbackPhrase
    # and the live sh pins TestInstallShC8R8InvalidCategoryCheck-
    # JarRefusedByR22Gate, TestInstallShC8R11CrcCorruptCategory-
    # CheckRefusedByR22Gate and TestInstallShC8R12LfsPointer*,
    # which all require the gate NOT to refuse these jars on
    # content. Only absence is the gate's business here.
    foreach ($jar in @("tools/aixfy-category-check.jar", "tools/desugar_jdk_libs-2.1.5.jar", "tools/desugar_jdk_libs_configuration-2.1.5.jar")) {
        $full = Join-Path $FromDir $jar
        if (-not (Test-Path $full)) { $missingJars += $jar }
    }
    # The kotlin-compiler jar is checked by glob, not by versioned
    # name, and the Xtend driver jar by glob too -- same as
    # package.bat step 6. runtime\ is a whole tree: require at
    # least one jar in it, and validity-check every jar it holds.
    $kotlinJars = @(Get-ChildItem (Join-Path $FromDir "compilers/kotlin-compiler") -Filter "kotlin-compiler-*.jar" -File -ErrorAction SilentlyContinue)
    if (-not $kotlinJars) { $missingJars += "compilers/kotlin-compiler/kotlin-compiler-*.jar" }
    foreach ($j in $kotlinJars) {
        if ($j.Length -eq 0) { $invalidJars += "compilers/kotlin-compiler/$($j.Name) (empty)" }
        elseif (-not (Test-ValidJarFile $j.FullName)) { $invalidJars += "compilers/kotlin-compiler/$($j.Name) (not a valid jar file)" }
        elseif (-not (Test-DeepValidJarFile $j.FullName)) { $invalidJars += "compilers/kotlin-compiler/$($j.Name) (not a valid jar file)" }
    }
    $xtendJars = @(Get-ChildItem (Join-Path $FromDir "compilers/xtend-compiler") -Filter "*.jar" -File -ErrorAction SilentlyContinue)
    if (-not $xtendJars) { $missingJars += "compilers/xtend-compiler/*.jar" }
    foreach ($j in $xtendJars) {
        if ($j.Length -eq 0) { $invalidJars += "compilers/xtend-compiler/$($j.Name) (empty)" }
        elseif (-not (Test-ValidJarFile $j.FullName)) { $invalidJars += "compilers/xtend-compiler/$($j.Name) (not a valid jar file)" }
        elseif (-not (Test-DeepValidJarFile $j.FullName)) { $invalidJars += "compilers/xtend-compiler/$($j.Name) (not a valid jar file)" }
    }
    $runtimeJars = @(Get-ChildItem (Join-Path $FromDir "runtime") -Filter "*.jar" -File -ErrorAction SilentlyContinue)
    if (-not $runtimeJars) { $missingJars += "runtime/*.jar" }
    foreach ($j in $runtimeJars) {
        if ($j.Length -eq 0) { $invalidJars += "runtime/$($j.Name) (empty)" }
        elseif (-not (Test-ValidJarFile $j.FullName)) { $invalidJars += "runtime/$($j.Name) (not a valid jar file)" }
        elseif (-not (Test-DeepValidJarFile $j.FullName)) { $invalidJars += "runtime/$($j.Name) (not a valid jar file)" }
    }
    # C8R9-02: the bundled AARs under tools\apk-aars\ are zips
    # too, but neither this gate nor doctor looked at them -- a
    # corrupt bundled AAR installed with exit 0 and failed only
    # later, loudly, at `aixfy apk` time. Require at least one
    # AAR, and validity-check every AAR the directory holds,
    # deep-checking each one (C8R11-01) so a body-corrupt AAR is
    # refused at the gate; doctor's deep check and the R-22
    # invalid-jar filter below stay the backstop for the jars
    # this gate does not list.
    $aarFiles = @(Get-ChildItem (Join-Path $FromDir "tools/apk-aars") -Filter "*.aar" -File -ErrorAction SilentlyContinue)
    if (-not $aarFiles) { $missingJars += "tools/apk-aars/*.aar" }
    foreach ($j in $aarFiles) {
        if ($j.Length -eq 0) { $invalidJars += "tools/apk-aars/$($j.Name) (empty)" }
        elseif (-not (Test-ValidJarFile $j.FullName)) { $invalidJars += "tools/apk-aars/$($j.Name) (not a valid jar file)" }
        elseif (-not (Test-DeepValidJarFile $j.FullName)) { $invalidJars += "tools/apk-aars/$($j.Name) (not a valid jar file)" }
    }
    if ($missingJars) {
        throw "Missing tool jars under ${FromDir}: $($missingJars -join ', ') -- -FromDir needs a dist\ tree with the full tool tree (run package.bat first, or point at a complete dist\)."
    }
    if ($invalidJars) {
        throw "Tool jars under $FromDir are not valid jar files: $($invalidJars -join ', ') -- a jar must be a non-empty zip archive (a zero-byte or garbage-content jar means an interrupted copy or a hand-assembled dist\; run package.bat first, or point at a complete dist\)."
    }
    # C5-L12: refuse a symlinked entry in the local tree before
    # copying -- Copy-Item -Recurse dereferences symlinks, so a
    # scan after the copy would see nothing.
    Test-NoStageSymlinks -Path $FromDir -Label "the local dist tree"
    Copy-Item $exe (Join-Path $Stage "aixfy.exe")
    foreach ($toolDir in @("platform", "runtime", "compilers", "optimizers", "tools")) {
        $src = Join-Path $FromDir $toolDir
        if (Test-Path $src) { Copy-Item $src (Join-Path $Stage $toolDir) -Recurse }
    }
    $icon = Join-Path $FromDir "icon.png"
    if (Test-Path $icon) { Copy-Item $icon (Join-Path $Stage "icon.png") }
    # FP1-3: the signed tools manifest (+sig), when the local dist
    # tree carries it (same names as the installed files).
    $manifest = Join-Path $FromDir ".aixfy-tools-manifest.json"
    if (Test-Path $manifest) { Copy-Item $manifest (Join-Path $Stage ".aixfy-tools-manifest.json") }
    $manifestSig = Join-Path $FromDir ".aixfy-tools-manifest.json.sig"
    if (Test-Path $manifestSig) { Copy-Item $manifestSig (Join-Path $Stage ".aixfy-tools-manifest.json.sig") }
    $Version = "local"
} else {
    # The releases live on both private repos (aixfy-cli-go and the
    # aixfy-cli mirror, identical assets); if the primary has no
    # release (it vanished twice before), fall back to the mirror.
    $MirrorRepo = "RiadDeveloper/aixfy-cli"
    # C8R4-02: the error for a release lookup that failed on both
    # repos. A 404 on both means the release/tag does not exist --
    # say so plainly: a token cannot help, and the old "is the
    # repo private?" hint sent the user chasing auth for a
    # mistyped version. A 401/403 on either keeps the token hint;
    # anything else names the statuses. The statuses come from
    # Get-Release, which records the last HTTP status in
    # $script:GetReleaseStatus (0 when the request never reached
    # GitHub).
    function Get-LatestTagFromWeb {
        param([string]$RepoName)
        try {
            $req = [System.Net.HttpWebRequest]::Create("https://github.com/$RepoName/releases/latest")
            $req.Method = "HEAD"
            $req.AllowAutoRedirect = $false
            $req.Timeout = 30000
            $req.UserAgent = "aixfy-installer"
            $resp = $req.GetResponse()
            $loc = $resp.Headers["Location"]
            $resp.Close()
            if ($loc -and ($loc -match '/releases/tag/([^/?#]+)$')) {
                return $Matches[1]
            }
        } catch {
            try {
                $req = [System.Net.HttpWebRequest]::Create("https://github.com/$RepoName/releases/latest")
                $req.Method = "GET"
                $req.AllowAutoRedirect = $true
                $req.Timeout = 30000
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
    function Get-ReleaseFetchError {
        param([int]$PrimaryStatus, [int]$MirrorStatus, [string]$NotFound, [string]$Auth)
        if (($PrimaryStatus -eq 404) -and ($MirrorStatus -eq 404)) { return $NotFound }
        if (($PrimaryStatus -eq 401) -or ($PrimaryStatus -eq 403) -or ($MirrorStatus -eq 401) -or ($MirrorStatus -eq 403)) { return $Auth }
        return "Could not reach the GitHub release API (HTTP $PrimaryStatus / $MirrorStatus) -- check the network and try again."
    }
    function Get-Release {
        param([string]$RepoName, [string]$Tag)
        $uri = if ($Tag) { "https://api.github.com/repos/$RepoName/releases/tags/$Tag" } else { "https://api.github.com/repos/$RepoName/releases/latest" }
        # C5-L6: the release JSON used to be fetched with
        # Invoke-RestMethod, which holds the whole body in memory
        # with no size check -- the one small download with no cap
        # (upgrade caps the release JSON at 10 MiB). Fetch to a
        # file and size-check it like the other small downloads.
        $releaseFile = Join-Path $Stage "release.json"
        try {
            Invoke-WebRequest -Uri $uri -Headers (Get-ApiHeaders) -UseBasicParsing -TimeoutSec 30 -OutFile $releaseFile
            Test-DownloadSize -File $releaseFile -MaxBytes 10485760 -Label "release JSON"
            $script:GetReleaseStatus = 200
            return Get-Content -Path $releaseFile -Raw | ConvertFrom-Json
        } catch {
            # C8R4-02: record the HTTP status before returning
            # $null -- every failure used to look the same, so a
            # mistyped version was misdiagnosed as an auth
            # problem. 0 means the request never reached GitHub
            # (network failure, not an HTTP status).
            $script:GetReleaseStatus = 0
            if ($_.Exception.Response -and $_.Exception.Response.StatusCode) {
                $script:GetReleaseStatus = [int]$_.Exception.Response.StatusCode
            }
            return $null
        } finally {
            if (Test-Path $releaseFile) { Remove-Item $releaseFile -Force -ErrorAction SilentlyContinue }
        }
    }
    $token = Get-GitHubToken
    $activeRepo = $Repo
    $useApi = [bool]$token
    $release = $null
    Write-Step 2 $TotalSteps "Resolving release from GitHub"
    if (-not $Version) {
        Write-Info "Finding the latest available release ..."
        if (-not $useApi) {
            # Public repo: resolve via web redirect (avoids GitHub's 60 req/hr unauthenticated API rate limit).
            $Version = Get-LatestTagFromWeb $Repo
            if (-not $Version) {
                $activeRepo = $MirrorRepo
                $Version = Get-LatestTagFromWeb $MirrorRepo
            }
        }
        if (-not $Version) {
            $activeRepo = $Repo
            $release = Get-Release $Repo ""
            $primaryStatus = $script:GetReleaseStatus
            if (-not $release) {
                $activeRepo = $MirrorRepo
                $release = Get-Release $MirrorRepo ""
            }
            if (-not $release) { throw (Get-ReleaseFetchError $primaryStatus $script:GetReleaseStatus "Neither $Repo nor $MirrorRepo has any release yet -- there is no latest release to install." "Could not determine the latest release (is the repo private? set `$env:GH_TOKEN or `$env:GITHUB_TOKEN).") }
            $Version = $release.tag_name
            if (-not $Version) { throw "Could not determine the latest release (is the repo private? set `$env:GH_TOKEN or `$env:GITHUB_TOKEN)." }
        }
        Write-Ok "Latest release resolved: $Version (from $activeRepo)"
    } else {
        Write-Info "Resolving release $Version ..."
        if ($useApi) {
            $release = Get-Release $Repo $Version
            $primaryStatus = $script:GetReleaseStatus
            if (-not $release) {
                $activeRepo = $MirrorRepo
                $release = Get-Release $MirrorRepo $Version
            }
            if (-not $release) { throw (Get-ReleaseFetchError $primaryStatus $script:GetReleaseStatus "Could not fetch release $Version from GitHub -- no release $Version exists on either repo ($Repo or $MirrorRepo). Check the version number; a token cannot help, the tag does not exist." "Could not fetch release $Version (is the repo private? set `$env:GH_TOKEN or `$env:GITHUB_TOKEN).") }
        } else {
            try {
                $probe = [System.Net.HttpWebRequest]::Create("https://github.com/$Repo/releases/tag/$Version")
                $probe.Method = "HEAD"; $probe.Timeout = 15000; $probe.UserAgent = "aixfy-installer"
                $pResp = $probe.GetResponse(); $pResp.Close()
                $activeRepo = $Repo
            } catch {
                $activeRepo = $MirrorRepo
            }
        }
        Write-Ok "Release resolved: $Version (from $activeRepo)"
    }
    $os = "windows"
    # Under 32-bit (WOW64) PowerShell on ARM64 Windows,
    # PROCESSOR_ARCHITECTURE reports x86 -- the real architecture
    # is in PROCESSOR_ARCHITEW6432, which is only set under WOW64.
    # Check it first, or the installer silently downloads the
    # x86_64 build (which only runs emulated) on ARM64 machines.
    $procArch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    $arch = if ([Environment]::Is64BitOperatingSystem) {
        if ($procArch -eq "ARM64") { "arm64" } else { "x86_64" }
    } else { throw "32-bit Windows is not supported -- no AIXFY release for it." }
    $archive = "AIXFY-$arch-$os.zip"
    $toolsArchive = "AIXFY-tools-$Version.zip"
    $manifestName = "AIXFY-tools-$Version.manifest.json"
    if ($release) {
        $binAsset = $release.assets | Where-Object { $_.name -eq $archive } | Select-Object -First 1
        $binSumAsset = $release.assets | Where-Object { $_.name -eq "$archive.sha256" } | Select-Object -First 1
        $toolsAsset = $release.assets | Where-Object { $_.name -eq $toolsArchive } | Select-Object -First 1
        $toolsSumAsset = $release.assets | Where-Object { $_.name -eq "$toolsArchive.sha256" } | Select-Object -First 1
        $manifestAsset = $release.assets | Where-Object { $_.name -eq $manifestName } | Select-Object -First 1
        $manifestSigAsset = $release.assets | Where-Object { $_.name -eq "$manifestName.sig" } | Select-Object -First 1
        if (-not $binAsset) { throw "Release $Version has no $archive asset." }
        if (-not $toolsAsset) { throw "Release $Version has no $toolsArchive asset -- a fresh install needs the full tool tree, not just the binary." }
        $binUrl = $binAsset.url
        $binSumUrl = if ($binSumAsset) { $binSumAsset.url } else { "" }
        $toolsUrl = $toolsAsset.url
        $toolsSumUrl = if ($toolsSumAsset) { $toolsSumAsset.url } else { "" }
        $manifestUrl = if ($manifestAsset) { $manifestAsset.url } else { "" }
        $manifestSigUrl = if ($manifestSigAsset) { $manifestSigAsset.url } else { "" }
    } else {
        $baseUrl = "https://github.com/$activeRepo/releases/download/$Version"
        $binUrl = "$baseUrl/$archive"
        $binSumUrl = "$baseUrl/$archive.sha256"
        $toolsUrl = "$baseUrl/$toolsArchive"
        $toolsSumUrl = "$baseUrl/$toolsArchive.sha256"
        $manifestUrl = "$baseUrl/$manifestName"
        $manifestSigUrl = "$baseUrl/$manifestName.sig"
    }

    Write-Step 3 $TotalSteps "Downloading release archives & manifests in parallel ($Version)"
    Initialize-AixfyDownloader
    $jobs = @()
    $binJob = New-Object AixfyDownloadJob
    $binJob.Name = $archive; $binJob.Url = $binUrl; $binJob.DestPath = (Join-Path $Stage $archive)
    $binJob.MaxBytes = 2147483648; $binJob.Optional = $false; $binJob.MultiPart = $true; $binJob.Token = $token
    $jobs += $binJob

    $toolsJob = New-Object AixfyDownloadJob
    $toolsJob.Name = $toolsArchive; $toolsJob.Url = $toolsUrl; $toolsJob.DestPath = (Join-Path $Stage $toolsArchive)
    $toolsJob.MaxBytes = 2147483648; $toolsJob.Optional = $false; $toolsJob.MultiPart = $true; $toolsJob.Token = $token
    $jobs += $toolsJob

    $binSumJob = $null
    if ($binSumUrl) {
        $binSumJob = New-Object AixfyDownloadJob
        $binSumJob.Name = "$archive.sha256"; $binSumJob.Url = $binSumUrl; $binSumJob.DestPath = (Join-Path $Stage "$archive.sha256")
        $binSumJob.MaxBytes = 10485760; $binSumJob.Optional = (-not [bool]$release); $binSumJob.MultiPart = $false; $binSumJob.Token = $token
        $jobs += $binSumJob
    }

    $toolsSumJob = $null
    if ($toolsSumUrl) {
        $toolsSumJob = New-Object AixfyDownloadJob
        $toolsSumJob.Name = "$toolsArchive.sha256"; $toolsSumJob.Url = $toolsSumUrl; $toolsSumJob.DestPath = (Join-Path $Stage "$toolsArchive.sha256")
        $toolsSumJob.MaxBytes = 10485760; $toolsSumJob.Optional = (-not [bool]$release); $toolsSumJob.MultiPart = $false; $toolsSumJob.Token = $token
        $jobs += $toolsSumJob
    }

    $manifestJob = $null
    if ($manifestUrl) {
        $manifestJob = New-Object AixfyDownloadJob
        $manifestJob.Name = $manifestName; $manifestJob.Url = $manifestUrl; $manifestJob.DestPath = (Join-Path $Stage ".aixfy-tools-manifest.json")
        $manifestJob.MaxBytes = 10485760; $manifestJob.Optional = (-not [bool]$release); $manifestJob.MultiPart = $false; $manifestJob.Token = $token
        $jobs += $manifestJob
    }

    $manifestSigJob = $null
    if ($manifestSigUrl) {
        $manifestSigJob = New-Object AixfyDownloadJob
        $manifestSigJob.Name = "$manifestName.sig"; $manifestSigJob.Url = $manifestSigUrl; $manifestSigJob.DestPath = (Join-Path $Stage ".aixfy-tools-manifest.json.sig")
        $manifestSigJob.MaxBytes = 10485760; $manifestSigJob.Optional = (-not [bool]$release); $manifestSigJob.MultiPart = $false; $manifestSigJob.Token = $token
        $jobs += $manifestSigJob
    }

    Invoke-ParallelDownload -Jobs $jobs

    Test-DownloadSize -File (Join-Path $Stage $archive) -MaxBytes 2147483648 -Label $archive
    $binSum = ""
    if ($binSumJob -and (-not $binSumJob.NotFound) -and (Test-Path $binSumJob.DestPath)) {
        Test-DownloadSize -File $binSumJob.DestPath -MaxBytes 10485760 -Label "$archive.sha256"
        $binSum = ((Get-Content $binSumJob.DestPath -TotalCount 1) -split '\s+')[0]
    }
    Test-Checksum -File (Join-Path $Stage $archive) -Expected $binSum -Label $archive
    Write-Ok "Verified SHA-256 checksum for $archive"

    Test-DownloadSize -File (Join-Path $Stage $toolsArchive) -MaxBytes 2147483648 -Label $toolsArchive
    $toolsSum = ""
    if ($toolsSumJob -and (-not $toolsSumJob.NotFound) -and (Test-Path $toolsSumJob.DestPath)) {
        Test-DownloadSize -File $toolsSumJob.DestPath -MaxBytes 10485760 -Label "$toolsArchive.sha256"
        $toolsSum = ((Get-Content $toolsSumJob.DestPath -TotalCount 1) -split '\s+')[0]
    }
    Test-Checksum -File (Join-Path $Stage $toolsArchive) -Expected $toolsSum -Label $toolsArchive
    Write-Ok "Verified SHA-256 checksum for $toolsArchive"

    if ($manifestJob -and (-not $manifestJob.NotFound) -and (Test-Path $manifestJob.DestPath)) {
        Test-DownloadSize -File $manifestJob.DestPath -MaxBytes 10485760 -Label $manifestName
        if ($manifestSigJob -and (-not $manifestSigJob.NotFound) -and (Test-Path $manifestSigJob.DestPath)) {
            Test-DownloadSize -File $manifestSigJob.DestPath -MaxBytes 10485760 -Label "$manifestName.sig"
            Write-Ok "Downloaded signed tools manifest & signature"
        } else {
            Write-Warn "Release $Version ships no $manifestName.sig -- the manifest is UNVERIFIED (jars are still hash-checked against it)."
        }
    } else {
        Write-Warn "Release $Version ships no $manifestName -- jar-security manifest will not be installed."
    }

    Write-Step 4 $TotalSteps "Extracting & verifying archives"
    # C4-L5: refuse a zip bomb before extracting it (Test-ZipSize
    # sums the entries' uncompressed lengths, like utils.Unzip's
    # 1 GiB cap on the upgrade path).
    Test-ZipSize -ZipPath (Join-Path $Stage $archive) -Label $archive
    Expand-Archive -Path (Join-Path $Stage $archive) -DestinationPath (Join-Path $Stage "bin-extract") -Force
    # The tools archive holds the tool dirs at its top level
    # (platform\, runtime\, compilers\, optimizers\, tools\).
    Test-ZipSize -ZipPath (Join-Path $Stage $toolsArchive) -Label $toolsArchive
    Expand-Archive -Path (Join-Path $Stage $toolsArchive) -DestinationPath $Stage -Force
    # C5-L12: refuse a symlinked entry in the extracted stage,
    # like install.sh's check_stage_symlinks after extraction.
    Test-NoStageSymlinks -Path $Stage -Label "the release archive"
    Move-Item (Join-Path $Stage "bin-extract\aixfy.exe") (Join-Path $Stage "aixfy.exe")
    Remove-Item (Join-Path $Stage "bin-extract") -Recurse -Force
    Remove-Item (Join-Path $Stage $archive), (Join-Path $Stage $toolsArchive) -Force
}

# Install into place. Only the distribution's own files are replaced
# (binary, icon.png, and the managed tool dirs); anything else under
# the install root is left alone -- including a legacy portable
# dependency store (dependencies\ or repository\) and cache\, which
# are user data.
if (-not (Test-Path $InstallDir)) { New-Item -ItemType Directory -Path $InstallDir | Out-Null }
# M-3 rollback state. Whether this run backed the old
# manifest/.sig up (.bak) or installed a new one: the rollback
# below restores only what this run touched -- a .bak left by an
# earlier crashed run must never overwrite the untouched installed
# manifest.
$ManifestBakCreated = $false
$ManifestSigBakCreated = $false
$ManifestInstalled = $false
$ManifestSigInstalled = $false

# Restore-ManifestBackup: put the manifest (+sig) back the way
# this run found it -- the .bak copy when one was backed up, or
# remove a manifest this run installed over a fresh install.
function Restore-ManifestBackup {
    $installedManifest = Join-Path $InstallDir ".aixfy-tools-manifest.json"
    $installedManifestSig = Join-Path $InstallDir ".aixfy-tools-manifest.json.sig"
    if ($ManifestBakCreated) {
        $manifestBak = "$installedManifest.bak"
        if (Test-Path $manifestBak) { Move-Item $manifestBak $installedManifest -Force }
    } elseif ($ManifestInstalled) {
        Remove-Item $installedManifest -Force -ErrorAction SilentlyContinue
    }
    if ($ManifestSigBakCreated) {
        $manifestSigBak = "$installedManifestSig.bak"
        if (Test-Path $manifestSigBak) { Move-Item $manifestSigBak $installedManifestSig -Force }
    } elseif ($ManifestSigInstalled) {
        Remove-Item $installedManifestSig -Force -ErrorAction SilentlyContinue
    }
}

# Restore-Exe: put the previous binary back from its .old backup
# (used on its own when the install refuses before any tool dir
# was swapped, and as part of Restore-Install below).
function Restore-Exe {
    $oldExe = Join-Path $InstallDir "aixfy.exe.old"
    if (Test-Path $oldExe) {
        $exe = Join-Path $InstallDir "aixfy.exe"
        if (Test-Path $exe) { Remove-Item $exe -Force -ErrorAction SilentlyContinue }
        try {
            Move-Item $oldExe $exe
        } catch {
            Write-Host "Error: ROLLBACK FAILED -- could not restore the previous aixfy.exe from aixfy.exe.old."
        }
    }
}

# Restore-Install: restore the previous install after a failure
# past the point of no return (a swap-loop failure, the R-22
# doctor gate refusing the install, or the final --help check
# refusing it). The gate runs AFTER the
# tool-dir swaps, so a refused install used to leave the new
# (mismatched) tool tree under the old manifest and every later
# build failed; the .old backups are kept until the final --help
# verification passes (see below), so the old tree can come back here. Any .old
# present was made by this run -- the pre-swap check below refuses
# when one is left over from an earlier run -- so every .old
# present belongs to this run; which ones are restored is decided
# by the flags below (C8R10-02), not by scanning for .old files.
# Best effort throughout: one unrestorable
# entry must not stop the rest, and the failure is reported, not
# hidden.
# C8R10-02: each component is restored or removed on its own
# record -- a tool dir (or the exe) this run installed fresh,
# with no previous copy to restore, is taken back instead of left
# in place; a dir this run never swapped is left alone. So a
# refused install over a mixed-state dir leaves exactly what was
# there before: the previous exe and/or tool dirs restored,
# nothing of this run's left behind. The fresh-install case is
# the same logic with nothing to restore (M8R9-07 holds). The
# flags (not the .old files) decide: the file-level trap calls
# Restore-Install a second time on a rethrown failure, after the
# first call already restored the .old backups -- reading the
# filesystem then would mistake the restored install for a fresh
# one and delete it.
function Restore-Install {
    foreach ($sub in @("platform", "runtime", "compilers", "optimizers", "tools")) {
        # C8R11-02: a dir counts as this run's when it is in
        # either list -- $SwappedToolDirs is appended only after
        # the swap Move-Item succeeds, but a dir whose swap failed
        # is already in $BackedUpToolDirs with its old tree in
        # .old, not in place, so skipping it strands the backup.
        if (($script:SwappedToolDirs -notcontains $sub) -and ($script:BackedUpToolDirs -notcontains $sub)) { continue }
        if ($script:BackedUpToolDirs -contains $sub) {
            # This dir had a previous copy, moved aside to .old:
            # put it back. A missing .old means an earlier
            # Restore-Install call already restored it -- leave
            # the restored dir alone.
            $oldTarget = Join-Path $InstallDir "$sub.old"
            if (Test-Path $oldTarget) {
                $target = Join-Path $InstallDir $sub
                if (Test-Path $target) { Remove-Item $target -Recurse -Force -ErrorAction SilentlyContinue }
                try {
                    Move-Item $oldTarget $target
                } catch {
                    Write-Host "Error: ROLLBACK FAILED -- could not restore the previous $sub from $sub.old. The install under $InstallDir is incomplete; restore $sub.old by hand or reinstall."
                }
            }
        } else {
            # No previous copy of this dir existed -- this run
            # installed it fresh, so take it back (C8R10-02).
            $target = Join-Path $InstallDir $sub
            if (Test-Path $target) { Remove-Item $target -Recurse -Force -ErrorAction SilentlyContinue }
        }
    }
    Restore-ManifestBackup
    if ($script:PreviousBinary) {
        Restore-Exe
    } elseif ($script:SwapStarted) {
        # No previous exe existed -- the exe in place is this
        # run's, so take it back (C8R10-02).
        $exeTarget = Join-Path $InstallDir "aixfy.exe"
        if (Test-Path $exeTarget) { Remove-Item $exeTarget -Force -ErrorAction SilentlyContinue }
    }
    if ($script:IconInstalled) { Remove-Item (Join-Path $InstallDir "icon.png") -Force -ErrorAction SilentlyContinue }
}

# Get-RefusalTail: the closing sentence of a refusal message
# after the swap. When this run displaced a complete previous
# install it was restored; on a fresh install there was nothing
# to restore, so the incomplete install was removed instead --
# claiming a restore there misled a first-time installer into
# believing a working tool was back (M8R9-07).
# C8R10-02: on a mixed-state dir the message names what actually
# happened per component -- the previous exe restored and the
# just-installed tool dirs removed, or the other way round -- and
# never claims a restore for a component that did not exist
# before this run.
function Get-RefusalTail {
    param([string]$NextSteps)
    if ($script:PreviousBinary -and $script:PreviousToolDirs) {
        return "The previous install has been restored; $NextSteps"
    }
    if ((-not $script:PreviousBinary) -and (-not $script:PreviousToolDirs)) {
        return "There was no previous install to restore; the incomplete install has been removed. $NextSteps"
    }
    if ($script:PreviousBinary) {
        return "The previous binary was restored and the just-installed tool dirs were removed; $NextSteps"
    }
    return "The previous tool dirs were restored and the just-installed binary was removed; $NextSteps"
}

# Get-RollbackPhrase: what Restore-Install is about to do, for
# messages printed before it runs ("the previous install was
# restored" / "the incomplete install was removed"). Mixed state
# (C8R10-02) names the per-component outcome the same way
# Get-RefusalTail does.
function Get-RollbackPhrase {
    if ($script:PreviousBinary -and $script:PreviousToolDirs) { return "the previous install was restored" }
    if ((-not $script:PreviousBinary) -and (-not $script:PreviousToolDirs)) { return "the incomplete install was removed" }
    if ($script:PreviousBinary) { return "the previous binary was restored and the just-installed tool dirs were removed" }
    return "the previous tool dirs were restored and the just-installed binary was removed"
}
# Copy to a temp name and rename over the old binary, like install.sh:
# Copy-Item truncates the destination in place, so replacing a binary
# that is currently running fails (or corrupts it mid-write); a rename
# swaps the name and the running process keeps its old file.
# M-3: a leftover aixfy.exe.old is the only copy of the previous
# binary -- same rule as the tool dirs below -- so refuse loudly
# instead of deleting it.
$oldExe = Join-Path $InstallDir "aixfy.exe.old"
if (Test-Path $oldExe) {
    throw "A previous install left $oldExe behind (its rollback backup) -- refusing to delete the only copy of the previous binary. Restore it by hand (move it back to aixfy.exe) or remove it once you have checked it, then reinstall."
}
$newExe = Join-Path $InstallDir "aixfy.exe.new"
Copy-Item (Join-Path $Stage "aixfy.exe") $newExe -Force
$exeTarget = Join-Path $InstallDir "aixfy.exe"
# Back the old binary up before replacing it, so a refused install
# below can restore it along with the tool tree (M-3). The backup
# is deleted only once the final --help verification passes
# (C8R8-01), not after the R-22 gate -- so a final-check refusal can
# still restore the previous binary.
if (Test-Path $exeTarget) { Move-Item $exeTarget $oldExe; $script:PreviousBinary = $true }
try {
    Move-Item $newExe $exeTarget -Force
    $script:SwapStarted = $true
} catch {
    Remove-Item $newExe -Force -ErrorAction SilentlyContinue
    Restore-Exe
    throw "Could not replace aixfy.exe -- is another aixfy process running? Close it and run the installer again. ($($_.Exception.Message))"
}
# The shipped icon is installed only when there is none yet: in a
# portable install the user's own default icon lives at this same
# path (<install root>\icon.png), and reinstalling must not clobber it.
$stageIcon = Join-Path $Stage "icon.png"
if ((Test-Path $stageIcon) -and (-not (Test-Path (Join-Path $InstallDir "icon.png")))) { Copy-Item $stageIcon (Join-Path $InstallDir "icon.png") -Force; $script:IconInstalled = $true }
foreach ($sub in @("platform", "runtime", "compilers", "optimizers", "tools")) {
    $oldTarget = Join-Path $InstallDir "$sub.old"
    if (Test-Path $oldTarget) {
        # FIMP-20: a leftover .old is the ONLY copy of the previous
        # tree -- a previous run failed after moving $sub aside (its
        # rollback failed). Deleting it here would destroy the
        # previous install with no way back, so refuse loudly
        # instead: the user restores it by hand (move it back to
        # $sub) or removes it once they have checked it, then
        # reinstalls.
        # The binary above was already swapped: put the old one back
        # (the tool dirs themselves are left alone for the user to
        # restore by hand, per the message below).
        Restore-Exe
        throw "A previous install left $oldTarget behind (its rollback backup) -- refusing to delete the only copy of the previous $sub. Restore it by hand (move it back to $sub) or remove it once you have checked it, then reinstall."
    }
}
foreach ($sub in @("platform", "runtime", "compilers", "optimizers", "tools")) {
    $target = Join-Path $InstallDir $sub
    $source = Join-Path $Stage $sub
    if (Test-Path $source) {
        # Copy to a temp name first and only then swap it in: the old
        # code deleted the installed dir BEFORE copying, so a failed
        # copy (disk full, I/O error) left the install broken with no
        # way back. A failed copy now aborts (ErrorActionPreference
        # is Stop) with the old dir untouched (same pattern as
        # install.sh).
        $newTarget = "$target.new"
        $oldTarget = "$target.old"
        if (Test-Path $newTarget) { Remove-Item $newTarget -Recurse -Force }
        try {
            Copy-Item $source $newTarget -Recurse
        } catch {
            if (Test-Path $newTarget) { Remove-Item $newTarget -Recurse -Force }
            Restore-Install
            throw
        }
        if (Test-Path $target) {
            try {
                Move-Item $target $oldTarget
            } catch {
                if (Test-Path $newTarget) { Remove-Item $newTarget -Recurse -Force }
                Restore-Install
                throw
            }
            $script:PreviousToolDirs = $true
            $script:BackedUpToolDirs += $sub
        }
        try {
            Move-Item $newTarget $target
        } catch {
            if (Test-Path $newTarget) { Remove-Item $newTarget -Recurse -Force }
            Restore-Install
            # C8R12-02: name the rollback outcome like the sh half
            # does ("failed to install $sub/ -- <rollback action>")
            # instead of rethrowing the raw Move-Item error, which
            # says nothing about what happened to the previous
            # install. Get-RollbackPhrase reads the same flags
            # Restore-Install just used, and Restore-Install does
            # not clear them, so the phrase names the outcome that
            # just happened.
            throw "Failed to install $sub/ -- $(Get-RollbackPhrase). ($($_.Exception.Message))"
        }
        # C8R10-02: record that this run swapped this dir in --
        # Restore-Install only touches dirs on this list or the
        # backed-up list, so a dir never reached by a partway swap
        # failure keeps the old tree.
        $script:SwappedToolDirs += $sub
        # M-3: the .old backup is NOT deleted here any more. It is
        # kept until the final --help verification passes (C8R8-01),
        # so any refused install -- at the R-22 gate or at the final
        # check -- can restore the previous tool tree; the backups
        # are deleted only after that final check passes.
    }
}
# R2-J4: the signed tools manifest (+sig), when the stage carries it
# (downloaded from the release, or copied from -FromDir), is
# installed LAST, after every tool-dir swap has succeeded. FP1-3
# installed it before the swap: any swap failure then left the NEW
# manifest over the OLD (or mixed) tool files, so every later
# VerifyJar failed until `aixfy upgrade --force`. The old manifest
# is backed up first, so even a copy failure here restores the
# previous manifest instead of leaving new tools under the old
# manifest (or vice versa). A fresh install without a manifest
# still never activates layer-1 jar enforcement.
$stageManifest = Join-Path $Stage ".aixfy-tools-manifest.json"
if (Test-Path $stageManifest) {
    $installedManifest = Join-Path $InstallDir ".aixfy-tools-manifest.json"
    $installedManifestSig = Join-Path $InstallDir ".aixfy-tools-manifest.json.sig"
    $manifestBak = "$installedManifest.bak"
    $manifestSigBak = "$installedManifestSig.bak"
    # The old manifest is backed up first, so even a copy failure
    # here restores the previous manifest instead of leaving new
    # tools under the old manifest (or vice versa). The .bak files
    # are kept until the final --help verification passes (M-3,
    # C8R8-01), not deleted here.
    if (Test-Path $installedManifest) { Copy-Item $installedManifest $manifestBak -Force; $ManifestBakCreated = $true }
    if (Test-Path $installedManifestSig) { Copy-Item $installedManifestSig $manifestSigBak -Force; $ManifestSigBakCreated = $true }
    try {
        Copy-Item $stageManifest $installedManifest -Force
        $ManifestInstalled = $true
        $stageManifestSig = Join-Path $Stage ".aixfy-tools-manifest.json.sig"
        if (Test-Path $stageManifestSig) {
            Copy-Item $stageManifestSig $installedManifestSig -Force
            $ManifestSigInstalled = $true
        } else {
            # D-04: the staged manifest ships no .sig -- remove a
            # stale installed one. It belongs to the old manifest
            # and would fail verification against the new one (the
            # same hazard the upgrade flow's
            # applyToolUpdateWithSig handles). The old .sig is
            # backed up above, so a refused install below restores
            # it.
            Remove-Item $installedManifestSig -Force -ErrorAction SilentlyContinue
        }
    } catch {
        Restore-Install
        throw "Could not install the tools manifest -- $(Get-RollbackPhrase). ($($_.Exception.Message))"
    }
}
# Verify the install actually landed: a partial copy must fail loudly
# here, not surface later as a mysterious build failure.
$missingInstalled = @("platform", "runtime", "compilers", "optimizers", "tools") | Where-Object { -not (Test-Path (Join-Path $InstallDir $_)) }
# C8R7-01: a zero-byte exe is not a landed binary -- treat it as
# missing, the same as an absent one.
$installedExeCheck = Join-Path $InstallDir "aixfy.exe"
if (-not (Test-Path $installedExeCheck) -or (Get-Item $installedExeCheck).Length -eq 0) { $missingInstalled += "aixfy.exe" }
if ($missingInstalled) {
    Restore-Install
    throw "Install incomplete -- missing under ${InstallDir}: $($missingInstalled -join ', ')."
}
Remove-Item $Stage -Recurse -Force

# R-22: verify the signed tools manifest against the installed
# tree with the tool's own verifier -- `aixfy doctor` checks the
# manifest signature and the processor jar hash via
# jarsecurity.VerifyJar, and its jar checks verify every own jar
# the same way. A stale or wrong-version manifest used to install
# "successfully" and only fail later at the first build, so a
# manifest failure refuses the install here. A missing/unsigned
# manifest only warns (old releases ship neither -- same policy as
# doctor itself), and any other doctor failure (no JDK yet, no
# network, a merely missing jar the -FromDir gate does not list)
# never refuses the install -- except a doctor failure naming a
# jar that is not a valid jar file, a jar-security failure (hash
# mismatch), and a jar that is a Git LFS pointer, not the real
# jar, which the filters below refuse on. A missing gate-listed
# jar refuses earlier, at the -FromDir gate, which lists the
# smoke-test jars plus the category-check and desugar-libs jars
# for presence; a present-but-pointer one of those still refuses
# here. Doctor's exit code is ignored on purpose -- it is 1
# whenever any check fails.
# C2-M2: doctor prints its check marks as UTF-8, but Windows
# PowerShell 5.1 reads a BOM-less script file as ANSI and decodes
# a native exe's output with [Console]::OutputEncoding (the OEM
# code page on a stock console) -- so a literal mark in this file
# decodes to mojibake and can never match, and the gate below
# would be dead on the documented .\install.ps1 / install.bat
# invocation. Build the marks from their code points instead
# (U+2717 fail mark, U+26A0 warn mark): the escapes are pure
# ASCII, so they survive any file decoding. Decode doctor's
# output as UTF-8 too, or the marks arrive as mojibake from the
# other side and still never match.
$failMark = [char]0x2717
$warnMark = [char]0x26A0
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$installedExe = Join-Path $InstallDir "aixfy.exe"
# C8R4-03: a binary that cannot launch throws a terminating error
# under $ErrorActionPreference = "Stop" -- the file-level trap
# cleans the stage + lock but never called Restore-Install, so
# the broken tree stayed installed and the leftover .old backups
# blocked the next run. Guard the call the way install.sh does
# (`doctor ... || true`): a launch failure lands in the blind
# branch below (refuse + Restore-Install) instead of aborting in
# the trap. A doctor that merely exits non-zero never throws --
# native exit codes are captured in $doctorOut -- so this only
# catches a binary that cannot launch at all.
# C8R6-02: run doctor from the install dir, not the caller's
# working directory -- doctor resolves each jar through
# ResolveLibPath, which substitutes jars from the CWD tree for
# missing installed ones, so run from a checkout holding a tool
# tree the gate verified the wrong tree. Push-Location /
# Pop-Location (rather than Start-Process -WorkingDirectory)
# keeps the output capture exactly as it was, and the exe dir
# and the CWD then both point at the installed tree, so no CWD
# substitution can happen.
$doctorDirPushed = $false
try {
    Push-Location $InstallDir
    $doctorDirPushed = $true
    $doctorOut = & $installedExe doctor 2>&1 | Out-String
} catch {
    $doctorOut = ""
} finally {
    if ($doctorDirPushed) { Pop-Location }
}
# Any own jar failing against the signed manifest means the
# manifest does not match the extracted tree -- refuse. This check
# runs first and does not depend on the manifest line: when the
# processor jar itself mismatches, or the manifest signature is
# bad, doctor reports no "Signed tools manifest" line at all (its
# manifest check bails out when the processor jar cannot be
# resolved), so the jar line is the only signal -- and a bad
# signature surfaces there as "failed verification: jar security:
# ..." (D-05), never as "missing: ...". Every VerifyJar failure
# carries a "jar security:" prefix, while a jar that is merely
# absent says "missing:" -- so this cannot trip on a missing jar.
# A jar that is present but corrupt says neither: doctor reports
# it as "is not a valid jar file", which the check below (C8R8-02)
# refuses on.
$failedManifest = ($doctorOut -split "`n") | Where-Object { ($_ -match $failMark) -and ($_ -match "jar security:") }
if ($failedManifest) {
    Restore-Install
    throw "The installed tools manifest does not match the installed tool tree:`n$($failedManifest -join "`n") Refusing to install. $(Get-RefusalTail 'fix the release files and re-run the installer.')"
}
# C8R8-02: a jar that is present but corrupt says neither "jar
# security:" nor "missing:" -- doctor reports it as a fail-mark
# line reading "is not a valid jar file", which the filter above
# never matches, so a corrupt jar installed as a complete success
# on the manifest-less -FromDir path. The -FromDir gate above now
# validity-checks the smoke-test jars, but doctor also checks jars
# the gate does not validity-check (e.g. the category-check jar), so this
# filter is the backstop for those. Scoped to that phrase only: a
# blanket refuse-on-any-fail would break the by-design no-JDK-yet
# install (doctor reports a fail-mark JDK line and the install
# correctly proceeds).
$failedInvalidJar = ($doctorOut -split "`n") | Where-Object { ($_ -match $failMark) -and ($_ -match "is not a valid jar") }
if ($failedInvalidJar) {
    Restore-Install
    throw "The installed tool tree contains a jar that is not a valid jar file:`n$($failedInvalidJar -join "`n") Refusing to install. $(Get-RefusalTail 'fix the release files and re-run the installer.')"
}
# C8R12-01: a jar that is a Git LFS pointer says none of the above
# either -- doctor reports it as a fail-mark line reading "is a Git
# LFS pointer, not the real jar" (checkJarFile checks the pointer
# first, before the zip check), which neither the "jar security:"
# filter nor the "is not a valid jar" filter matches, so a pointer
# category-check / desugar-libs jar -- the jars the -FromDir gate
# lists for presence only, not validity -- installed with exit 0. Refuse on that phrase
# too, the same way.
$failedLfsPointer = ($doctorOut -split "`n") | Where-Object { ($_ -match $failMark) -and ($_ -match "is a Git LFS pointer") }
if ($failedLfsPointer) {
    Restore-Install
    throw "The installed tool tree contains a jar that is a Git LFS pointer, not the real jar:`n$($failedLfsPointer -join "`n") Refusing to install. $(Get-RefusalTail 'fix the release files and re-run the installer.')"
}
# C1-M1: the Gradle launcher jar's manifest-hash failure is only a
# warning in doctor (Maven covers sync without Gradle), so it
# surfaces as a warn-mark line, never a fail-mark line -- but a
# launcher that disagrees
# with the signed manifest is exactly what this gate exists to
# catch, so a warn-mark jar-security line refuses the install too. The
# "Signed tools manifest" line itself is excluded: a missing or
# unsigned manifest only warns (old releases ship neither -- same
# policy as doctor), and that line is handled by the manifest
# check below. The per-jar "no signed tools manifest" warnings
# are excluded for the same reason: they only ever mean there is
# no manifest at all (a dist/ install built without signing keys ships none, like old
# releases), so each own jar warns and the install proceeds --
# without this, every manifest-less install refuses. A real
# hash mismatch against a present manifest never says "no signed
# tools manifest", so the exclusion cannot hide one.
# C2-M1: a manifest present WITHOUT a .sig warns a second way --
# verifyOwnJar logs "jar security: ... tools manifest has no
# signature file ..." once per doctor run, and that line contains
# neither of the two phrases above, so the gate used to refuse an
# install the installer itself had just staged with an
# "UNVERIFIED" warning. Exclude it too: it only ever means the
# manifest is unsigned, which doctor itself only warns about.
$warnManifest = ($doctorOut -split "`n") | Where-Object { ($_ -match $warnMark) -and ($_ -match "jar security:") -and ($_ -notmatch "Signed tools manifest") -and ($_ -notmatch "no signed tools manifest") -and ($_ -notmatch "has no signature file") }
if ($warnManifest) {
    Restore-Install
    throw "The installed tools manifest does not match the installed tool tree:`n$($warnManifest -join "`n") Refusing to install. $(Get-RefusalTail 'fix the release files and re-run the installer.')"
}
$manifestLine = ($doctorOut -split "`n") | Where-Object { $_ -match "Signed tools manifest" } | Select-Object -First 1
if ($manifestLine) {
    if ($manifestLine -match $failMark) {
        Restore-Install
        throw "The installed tools manifest FAILED verification:$($manifestLine -replace '^.*Signed tools manifest','') Refusing to install a tool tree whose manifest does not match it. $(Get-RefusalTail 'restore the release files and re-run the installer (or run `aixfy upgrade --force` once a signed release is available).')"
    } elseif ($manifestLine -match $warnMark) {
        Write-Host "Warning:$($manifestLine -replace '^.*Signed tools manifest','')"
    } else {
        Write-Host "Verified: signed tools manifest matches the installed tool tree."
    }
} else {
    # C8-06 / C8R2-01: this run installed a manifest, so a missing
    # manifest line means the gate has no verdict to read -- but
    # that is NOT only the blind-gate case (doctor crashed /
    # truncated output). Doctor's manifest check also bails out
    # when the processor jar itself cannot be resolved, and then
    # doctor DOES report the cause -- as a fail line with a
    # "missing:" detail ("Annotation processor jar -- missing:
    # ..."), which carries no "jar security:" prefix, so neither
    # filter above fires and the run lands here. Refuse + roll back
    # like the other gate refusals above, but print doctor's fail
    # lines (or the whole captured output when there are none)
    # with the refusal, so the real cause reaches the operator
    # instead of a misleading "fix the release files". The warning
    # below stays for the genuinely manifest-less case.
    if ($ManifestInstalled) {
        $failLines = ($doctorOut -split "`n") | Where-Object { $_ -match $failMark }
        if ($failLines) {
            $doctorDetail = "Doctor reported these failures (this also happens when the processor jar itself is missing from the staged tree -- doctor's manifest check bails out then):`n$($failLines -join "`n")"
        } else {
            $doctorDetail = "Doctor output:`n$doctorOut"
        }
        Restore-Install
        throw "The installer staged a signed tools manifest but doctor reported no manifest check -- the gate cannot verify the installed tool tree. $doctorDetail Refusing to install. $(Get-RefusalTail 'fix the release files and re-run the installer.')"
    }
    Write-Host "Warning: could not probe the signed tools manifest (doctor reported no manifest check) -- own jars run without the manifest hash check."
}

# The R-22 gate passed: the new tree matches its manifest, so the
# install proceeds to the final --help verification. The rollback
# backups are deleted only after that check passes (C8R8-01), not
# here, so a final-check refusal can still restore the previous tree.

Write-Ok "Installed AIXFY $Version to $InstallDir"

Write-Step 5 $TotalSteps "Configuring environment (PATH & JDK)"
# --- PATH (user level, no admin) ---
$exePath = Join-Path $InstallDir "aixfy.exe"
if (-not $NoPathUpdate) {
    $userPath = [Environment]::GetEnvironmentVariable("Path", "User")
    if (-not $userPath) { $userPath = "" }
    $entries = $userPath -split ';' | Where-Object { $_ }
    $normEntries = $entries | ForEach-Object { $_.TrimEnd('\', '/') }
    if ($normEntries -contains $InstallDir) {
        Write-Ok "aixfy is already on PATH"
    } else {
        $newPath = if ($userPath) { "$userPath;$InstallDir" } else { $InstallDir }
        [Environment]::SetEnvironmentVariable("Path", $newPath, "User")
        $sessionEntries = ($env:Path -split ';' | Where-Object { $_ } | ForEach-Object { $_.TrimEnd('\', '/') })
        if ($sessionEntries -notcontains $InstallDir) { $env:Path = "$env:Path;$InstallDir" }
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
        Write-Ok "Added $InstallDir to the user PATH (new terminals will pick it up)"
    }
} else {
    Write-Warn "Skipped PATH setup (-NoPathUpdate). Add this directory to User PATH manually:"
    Write-Info $InstallDir
}

# --- JDK ---
$javac = Get-Command javac -ErrorAction SilentlyContinue
if ($javac) {
    Write-Ok "JDK found: $(javac -version 2>&1)"
} else {
    Write-Warn "No JDK found (javac is not on PATH). aixfy needs a JDK to build extensions."
    Write-Info "Install Adoptium Temurin 17+: https://adoptium.net/temurin/releases"
    Write-Info "Then run: aixfy doctor"
}

Write-Step 6 $TotalSteps "Verifying installation"

# --- Verify: the installed binary runs. ---
# C8R7-01: the exit code alone proves nothing -- any program that
# exits 0 would pass. Require real output naming the CLI -- and
# anchor it to the START of a line: a foreign program echoes its
# own argv[0] in its usage line, and argv[0] here is
# $InstallDir\aixfy.exe, so a bare -match 'aixfy' would match e.g.
# a foreign exe's "Usage: C:\...\aixfy\aixfy.exe ..." (the sh side
# proved the same trap live with /bin/true). The real CLI prints
# its name at a line start ("Aixfy CLI -- ..." banner,
# "  aixfy [flags]" usage); a dead or foreign binary never does.
Write-Host ""
$helpOut = & $exePath --help 2>&1 | Out-String
if ($LASTEXITCODE -ne 0) { throw "$exePath --help failed (exit $LASTEXITCODE)." }
if (-not $helpOut -or $helpOut -notmatch '(?m)^\s*aixfy(\s|$)') { throw "$exePath --help produced no output starting with 'aixfy' -- the installed binary does not look like the aixfy CLI." }
Write-Host "Verified: $exePath runs."
# C8R8-01: the rollback backups are deleted only now -- after the
# final verification passed, not after the R-22 gate. The gate
# passing used to delete them, so a final-check refusal left the
# broken binary installed and destroyed the previous working
# install with no backup left. They are still deleted here, not
# in the swap loop above (M-3), so any refused install can still
# restore the previous tree -- the file-level trap calls
# Restore-Install on the throws above, and it now finds the
# backups still in place.
foreach ($sub in @("platform", "runtime", "compilers", "optimizers", "tools")) {
    $oldTarget = Join-Path $InstallDir "$sub.old"
    if (Test-Path $oldTarget) { Remove-Item $oldTarget -Recurse -Force }
}
Remove-Item (Join-Path $InstallDir "aixfy.exe.old") -Force -ErrorAction SilentlyContinue
Remove-Item (Join-Path $InstallDir ".aixfy-tools-manifest.json.bak") -Force -ErrorAction SilentlyContinue
Remove-Item (Join-Path $InstallDir ".aixfy-tools-manifest.json.sig.bak") -Force -ErrorAction SilentlyContinue
# C5-L9: the session-PATH add above was fixed in FIMP-24 to split
# on ';' and compare entries exactly, because the substring check
# matched any entry merely containing the dir (e.g.
# C:\tools\aixfy2) -- but this final verification still used the
# substring form, so with C:\tools\aixfy2 on PATH it ran THAT
# install's `aixfy --help` and printed "Verified" even though
# THIS install's dir is not on PATH. Compare entries exactly,
# like the session-add check (and like install.sh's
# already_on_path), so a dir merely containing this one never
# counts -- and a dir carrying [ ] never misbehaves, since
# -contains is not a wildcard match.
$sessionVerifyEntries = ($env:Path -split ';' | Where-Object { $_ } | ForEach-Object { $_.TrimEnd('\', '/') })
if ($sessionVerifyEntries -contains $InstallDir) {
    aixfy --help | Out-Null
    if ($LASTEXITCODE -eq 0) { Write-Host "Verified: 'aixfy' works from this shell." }
}

Write-Host ""
Write-Host "Done. Open a new terminal, then run:"
Write-Host "  aixfy doctor"
Write-Host "  aixfy --help"
# C4-L6: the install is done -- release the lock (the trap above
# releases it on any terminating error).
Release-InstallLock
