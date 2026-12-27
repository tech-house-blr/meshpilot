# MeshPilot agent installer (Windows). Usage, as shown on the Machines page, in PowerShell:
#   & ([scriptblock]::Create((irm https://YOUR-SERVER/install.ps1))) -Server https://YOUR-SERVER -Code CODE
# It downloads the agent, checks its SHA-256, enrols it with your one-time code and sets it to start when you sign in.
# If ffmpeg is missing it installs it with winget; -NoFFmpeg skips that. No administrator rights are needed.
param(
    [string]$Server,
    [string]$Code,
    [string]$Addr,     # this machine's address, if it has no Tailscale
    [string]$Name,
    [string]$Version = "latest",
    [string]$Base,     # download from another place (a folder URL holding the binary and SHA256SUMS)
    [switch]$NoFFmpeg
)
$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"  # the progress bar makes downloads very slow in Windows PowerShell
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

# Errors are thrown, not exited with: this runs inside your own PowerShell window.
function Fail($message) { throw "meshpilot-install: $message" }

if (-not $Server -or -not $Code) { Fail "need -Server URL and -Code CODE (the Machines page shows the full command)" }
if ($env:PROCESSOR_ARCHITECTURE -ne "AMD64" -and $env:PROCESSOR_ARCHITEW6432 -ne "AMD64") { Fail "only 64-bit x86 Windows has a build" }

$repo = "tech-house-blr/meshpilot"
if (-not $Base) {
    if ($Version -eq "latest") { $Base = "https://github.com/$repo/releases/latest/download" }
    else { $Base = "https://github.com/$repo/releases/download/v$($Version.TrimStart('v'))" }
}
$file = "meshpilot-agent-windows-amd64.exe"
$tmp = Join-Path ([IO.Path]::GetTempPath()) ([Guid]::NewGuid().ToString())
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    Write-Host "Downloading $file ($Version)..."
    Invoke-WebRequest -UseBasicParsing -Uri "$Base/$file" -OutFile "$tmp\$file"
    Invoke-WebRequest -UseBasicParsing -Uri "$Base/SHA256SUMS" -OutFile "$tmp\SHA256SUMS"
    $want = Get-Content "$tmp\SHA256SUMS" | ForEach-Object { $f = -split $_; if ($f[1] -eq $file) { $f[0] } } | Select-Object -First 1
    if (-not $want) { Fail "SHA256SUMS has no entry for $file" }
    $got = (Get-FileHash -Algorithm SHA256 "$tmp\$file").Hash
    if ($want -ne $got) { Fail "checksum mismatch (expected $want, got $got); nothing was installed" }
    Write-Host "Checksum OK."

    $dest = Join-Path $env:LOCALAPPDATA "MeshPilot"
    New-Item -ItemType Directory -Force -Path $dest | Out-Null
    $exe = Join-Path $dest "meshpilot-agent.exe"
    # A running program cannot be overwritten, but it can be renamed.
    if (Test-Path $exe) { Move-Item -Force $exe "$exe.old-$([DateTime]::Now.Ticks)" }
    Move-Item "$tmp\$file" $exe
} finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}

$enrol = @("enrol", "--server", $Server, "--code", $Code)
if ($Addr) { $enrol += @("--addr", $Addr) }
if ($Name) { $enrol += @("--name", $Name) }
& $exe @enrol
if ($LASTEXITCODE -ne 0) { Fail "enrolment failed" }

$service = @("install-service")
if ($Addr) { $service += @("--listen", $Addr) }
if ($NoFFmpeg) { $service += "--no-ffmpeg" }
& $exe @service
if ($LASTEXITCODE -ne 0) { Fail "could not set the agent to start at login" }

Write-Host ""
Write-Host "Done. It should appear as active under Agents on the Machines page. Compare the fingerprint above with the one shown there."
Write-Host "Remove it later with: & '$exe' uninstall   (then revoke it on the Machines page)"
