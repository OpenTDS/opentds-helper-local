# Waits until the executable answers, or fails after 30 seconds.
param([Parameter(Mandatory)][string]$Url)
for ($i = 0; $i -lt 60; $i++) {
    try {
        $r = Invoke-WebRequest -Uri $Url -UseBasicParsing -TimeoutSec 2
        if ($r.StatusCode -eq 200) { Write-Host "up: $Url"; exit 0 }
    } catch { }
    Start-Sleep -Milliseconds 500
}
Write-Host "::error::the executable did not answer at $Url"
Get-Content helperapi.log, helperapi-err.log -ErrorAction SilentlyContinue
exit 1
