param(
    [int]$Users = 100,
    [int]$MessagesPerUser = 20,
    [string]$Pace = "0s"
)

$ErrorActionPreference = "Stop"
$backendDir = Join-Path $PSScriptRoot "..\backend"
Push-Location $backendDir

try {
    $lbBin  = Join-Path $env:TEMP "rtchat-lb-bench.exe"
    $srvBin = Join-Path $env:TEMP "rtchat-srv-bench.exe"
    $ltBin  = Join-Path $env:TEMP "rtchat-lt-bench.exe"

    Write-Host "Building load balancer, server, and loadtest binaries..."
    go build -o $lbBin .\cmd\lb
    go build -o $srvBin .\cmd\server
    go build -o $ltBin .\cmd\loadtest

    # Point servers at TEST_DATABASE_URL (chat_test) so chat_db stays untouched
    if (Test-Path ".env") {
        Get-Content ".env" | ForEach-Object {
            $line = $_.Trim()
            if ($line -and -not $line.StartsWith("#") -and $line.Contains("=")) {
                $parts = $line.Split("=", 2)
                $k = $parts[0].Trim()
                $v = $parts[1].Trim().Trim('"').Trim("'")
                if (-not [Environment]::GetEnvironmentVariable($k)) {
                    [Environment]::SetEnvironmentVariable($k, $v)
                }
            }
        }
    }
    if ($env:TEST_DATABASE_URL) {
        $env:DATABASE_URL = $env:TEST_DATABASE_URL
    }

    $lbProc = Start-Process -FilePath $lbBin -ArgumentList "-addr","127.0.0.1:18080","-backends","http://127.0.0.1:18081,http://127.0.0.1:18082","-embedded-redis","127.0.0.1:16379" -PassThru -WindowStyle Hidden
    Start-Sleep -Seconds 1

    $env:REDIS_URL = "redis://127.0.0.1:16379/0"
    $env:ALLOWED_ORIGIN = "http://localhost:5173"

    $env:PORT = "18081"
    $env:INSTANCE_ID = "server-1"
    $s1 = Start-Process -FilePath $srvBin -PassThru -WindowStyle Hidden

    $env:PORT = "18082"
    $env:INSTANCE_ID = "server-2"
    $s2 = Start-Process -FilePath $srvBin -PassThru -WindowStyle Hidden

    Start-Sleep -Seconds 2

    & $ltBin `
        -url "http://127.0.0.1:18080" `
        -origin "http://localhost:5173" `
        -users $Users `
        -messages-per-user $MessagesPerUser `
        -pace $Pace `
        -upstreams "http://127.0.0.1:18081,http://127.0.0.1:18082" `
        -cleanup-test-db
}
finally {
    foreach ($p in $s1, $s2, $lbProc) {
        if ($p -and -not $p.HasExited) {
            Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue
        }
    }
    Start-Sleep -Milliseconds 300
    Remove-Item $lbBin, $srvBin, $ltBin -ErrorAction SilentlyContinue
    Pop-Location
}
