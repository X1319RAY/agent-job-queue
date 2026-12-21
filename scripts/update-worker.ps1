# Update a Windows worker: wait until it is idle, stop it, replace ajq.exe,
# and start it again hidden, with its log in a new file per start.
#
# Nothing about your machine is built in: give the install folder with -Dir
# or the AJQ_DIR environment variable (keep your values in your own wrapper or
# user environment, not in this repository). Copy the new binary to
# <Dir>\ajq-new.exe first, or name it with -NewExe.
#   powershell -ExecutionPolicy Bypass -File update-worker.ps1 -Dir C:\path\to\ajq
#   $env:AJQ_DIR = 'C:\path\to\ajq'; powershell -ExecutionPolicy Bypass -File update-worker.ps1 -NewExe D:\dl\ajq.exe
#   powershell -ExecutionPolicy Bypass -File scripts\update-worker.ps1 -Dir C:\path\to\ajq -Build
#
# Parameters (environment variable in brackets):
#   -Dir      folder holding ajq.exe [AJQ_DIR] (required)
#   -Config   worker config [AJQ_WORKER_CONFIG] (default <Dir>\worker.json)
#   -LogDir   where worker-<time>.log goes [AJQ_WORKER_LOG_DIR] (default <Dir>\data)
#   -NewExe   the new binary (default <Dir>\ajq-new.exe)
#   -Build    build the new binary first from the checkout this script is in
#             (needs Go; written to <Dir>\ajq-new.exe)
#   -Release V  use dist\release\V\ajq_V_windows_amd64.exe from that checkout
#             (made by scripts/build-release.sh V)
#   -WaitSeconds  how long to wait for a running job (default 1800)
#   -Force    stop the worker even if a job is still running after the wait
#
# The previous binary is kept as ajq.exe.old. If the new worker does not
# stay up, the old binary is put back and started again.
# A worker running a job is not stopped (that would kill the agent CLI and
# cost the job an attempt) unless -Force is given.
param(
	[string]$Dir = $env:AJQ_DIR,
	[string]$Config = $env:AJQ_WORKER_CONFIG,
	[string]$LogDir = $env:AJQ_WORKER_LOG_DIR,
	[string]$NewExe = '',
	[switch]$Build,
	[string]$Release = '',
	[int]$WaitSeconds = 1800,
	[switch]$Force
)
$ErrorActionPreference = 'Stop'
if (-not $Dir) { throw 'give the install folder with -Dir or AJQ_DIR' }
$repo = Split-Path -Parent $PSScriptRoot
if (($Build -and $Release) -or (($Build -or $Release) -and $NewExe)) { throw 'use only one of -NewExe, -Build and -Release' }
if ($Release) {
	$NewExe = Join-Path $repo "dist\release\$Release\ajq_${Release}_windows_amd64.exe"
	if (-not (Test-Path $NewExe)) { throw "not built yet: $NewExe (run: scripts/build-release.sh $Release)" }
}
if (-not $NewExe) { $NewExe = Join-Path $Dir 'ajq-new.exe' }
if ($Build) {
	if (-not (Test-Path (Join-Path $repo 'go.mod'))) { throw "-Build needs the script to be in the repository's scripts folder (no go.mod in $repo)" }
	# Native tools may write to stderr; do not let that stop the script.
	$ErrorActionPreference = 'Continue'
	$version = (& git -C $repo describe --tags --always --dirty 2>$null)
	if ($LASTEXITCODE -ne 0 -or -not $version) { $version = 'dev' }
	Write-Host "building $version -> $NewExe"
	$env:CGO_ENABLED = '0'; $env:GOOS = 'windows'; $env:GOARCH = 'amd64'
	Push-Location $repo
	& go build -trimpath -ldflags "-s -w -X main.version=$version" -o $NewExe ./cmd/ajq
	$built = $LASTEXITCODE
	Pop-Location
	$ErrorActionPreference = 'Stop'
	if ($built -ne 0) { throw 'go build failed; nothing changed' }
}
if (-not $Config) { $Config = Join-Path $Dir 'worker.json' }
if (-not $LogDir) { $LogDir = Join-Path $Dir 'data' }
$exe = [IO.Path]::GetFullPath((Join-Path $Dir 'ajq.exe'))
if (-not (Test-Path $Config)) { throw "worker config not found: $Config" }

if (-not (Test-Path $NewExe)) { throw "new binary not found: $NewExe (copy it there, or use -Build, -Release or -NewExe)" }
$newVersion = & $NewExe version
if ($LASTEXITCODE -ne 0) { throw "$NewExe does not run" }
Write-Host "new binary: $newVersion"

# Only workers started from this folder's ajq.exe (-eq ignores case).
function Get-Workers {
	@(Get-CimInstance Win32_Process -Filter "Name = 'ajq.exe'" |
		Where-Object { $_.ExecutablePath -eq $exe -and $_.CommandLine -match '\sworker(\s|$)' })
}

# Child processes other than the console host mean an agent CLI is running.
function Get-Jobs {
	$out = @()
	foreach ($w in Get-Workers) {
		$out += @(Get-CimInstance Win32_Process -Filter "ParentProcessId = $($w.ProcessId)" |
			Where-Object { $_.Name -ne 'conhost.exe' })
	}
	$out
}

function Start-Worker {
	New-Item -ItemType Directory -Force -Path $LogDir | Out-Null
	$log = Join-Path $LogDir ('worker-' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '.log')
	Start-Process -FilePath $exe -ArgumentList 'worker', '--config', ('"' + $Config + '"') -WorkingDirectory $Dir `
		-WindowStyle Hidden -RedirectStandardError $log -RedirectStandardOutput (Join-Path $LogDir 'worker-stdout.log')
	Start-Sleep -Seconds 5
	if ((Get-Workers).Count -eq 0) { return $null }
	return $log
}

$waited = 0
while ((Get-Jobs).Count -gt 0) {
	if ($waited -ge $WaitSeconds) {
		if (-not $Force) { throw "the worker is still running a job after $waited s; nothing changed (rerun later, or add -Force)" }
		Write-Warning 'stopping the worker during a job (-Force); the job will be retried'
		break
	}
	if ($waited -eq 0) { Write-Host 'waiting for the worker to finish its current job...' }
	Start-Sleep -Seconds 10
	$waited += 10
}

foreach ($w in Get-Workers) { Stop-Process -Id $w.ProcessId -Force }
Start-Sleep -Seconds 2
if ((Get-Workers).Count -gt 0) { throw 'the old worker did not stop' }

if (Test-Path $exe) { Copy-Item $exe "$exe.old" -Force }
Copy-Item $NewExe $exe -Force
Write-Host "replaced $exe (previous: $exe.old)"

$log = Start-Worker
if ($log) {
	Write-Host "ok: worker running $(& $exe version), log $log"
	exit 0
}
Write-Warning 'the new worker did not stay up; restoring the previous binary'
if (Test-Path "$exe.old") {
	Copy-Item "$exe.old" $exe -Force
	$log = Start-Worker
	if ($log) { Write-Warning "rolled back: worker running $(& $exe version), log $log" }
}
exit 1
