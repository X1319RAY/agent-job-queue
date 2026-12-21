# Update a Windows worker: wait until it is idle, stop it, replace ajq.exe,
# and start it again the same way the Startup shortcut does
# (docs/operations.md, "Windows worker").
#
# Copy the new binary next to the old one first, then run in PowerShell:
#   powershell -ExecutionPolicy Bypass -File C:\ajq\update-worker.ps1
#   powershell -ExecutionPolicy Bypass -File C:\ajq\update-worker.ps1 -NewExe D:\dl\ajq.exe
#
# The previous binary is kept as ajq.exe.old. If the new worker does not
# stay up, the old binary is put back and started again.
# A worker running a job is not stopped (that would kill the agent CLI and
# cost the job an attempt): the script waits up to -WaitSeconds, then gives up
# unless -Force is given.
param(
	[string]$Dir = 'C:\ajq',
	[string]$NewExe = '',
	[int]$WaitSeconds = 1800,
	[switch]$Force
)
$ErrorActionPreference = 'Stop'
if ($NewExe -eq '') { $NewExe = Join-Path $Dir 'ajq-new.exe' }
$exe = Join-Path $Dir 'ajq.exe'
$config = Join-Path $Dir 'worker.json'
$data = Join-Path $Dir 'data'

if (-not (Test-Path $NewExe)) { throw "new binary not found: $NewExe" }
$newVersion = & $NewExe version
if ($LASTEXITCODE -ne 0) { throw "$NewExe does not run" }
Write-Host "new binary: $newVersion"

function Get-Workers {
	@(Get-CimInstance Win32_Process -Filter "Name = 'ajq.exe'" |
		Where-Object { $_.CommandLine -match '\sworker(\s|$)' })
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
	New-Item -ItemType Directory -Force -Path $data | Out-Null
	$log = Join-Path $data ('worker-' + (Get-Date -Format 'yyyyMMdd-HHmmss') + '.log')
	Start-Process -FilePath $exe -ArgumentList 'worker', '--config', $config -WorkingDirectory $Dir `
		-WindowStyle Hidden -RedirectStandardError $log -RedirectStandardOutput (Join-Path $data 'worker-stdout.log')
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
