# Starts a three-node Raft cluster on localhost for development (Windows).
#
# The repository only shipped scripts/start_cluster.sh, which needs bash. This
# is the PowerShell equivalent and takes the same care:
#   * builds the package (./cmd/node), not cmd/node/main.go — the package also
#     contains api.go, so the single-file form fails with "undefined: newAPI"
#   * gives every node its own -data_dir, because bbolt takes an exclusive lock
#     on its file and three nodes sharing one directory cannot all start
#   * enables the Failure Lab only with -EnableChaos
#
#   powershell -ExecutionPolicy Bypass -File scripts\start_cluster.ps1

param(
    [switch]$EnableChaos
)

$ErrorActionPreference = 'Stop'
Set-Location (Join-Path $PSScriptRoot '..')

$chaos = $EnableChaos.IsPresent.ToString().ToLowerInvariant()

foreach ($port in 8001,8002,8003,9001,9002,9003) {
    $probe = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, $port)
    try { $probe.Start() } finally { $probe.Stop() }
}
$logdir = New-Item -ItemType Directory -Force (Join-Path '.verify-logs' ([guid]::NewGuid().ToString()))

Write-Host 'Building...'
& go build -o .\raft-node-local.exe .\cmd\node
if ($LASTEXITCODE -ne 0) {
    Write-Error 'Build failed.'
    exit 1
}

foreach ($d in 'data\node1', 'data\node2', 'data\node3') {
    New-Item -ItemType Directory -Force -Path $d | Out-Null
}

function Start-Node {
    param($Id, $Http, $Raft, $Peers)

    Write-Host "Starting $Id (http $Http, raft $Raft)..."
    return Start-Process -FilePath '.\raft-node-local.exe' `
        -ArgumentList @(
            "-id=$Id",
            "-http_addr=127.0.0.1:$Http",
            "-raft_addr=127.0.0.1:$Raft",
            "-peers=$Peers",
            "-data_dir=data/$Id",
            "-enable-chaos=$chaos"
        ) `
        -RedirectStandardOutput "$logdir/$Id.log" `
        -RedirectStandardError "$logdir/$Id.err.log" `
        -PassThru -WindowStyle Hidden
}

try {
# Followers first, so node1 has someone to talk to when it campaigns.
$p2 = Start-Node -Id 'node2' -Http 8002 -Raft 9002 -Peers '127.0.0.1:9001,127.0.0.1:9003'
$p3 = Start-Node -Id 'node3' -Http 8003 -Raft 9003 -Peers '127.0.0.1:9001,127.0.0.1:9002'
Start-Sleep -Seconds 2
$p1 = Start-Node -Id 'node1' -Http 8001 -Raft 9001 -Peers '127.0.0.1:9002,127.0.0.1:9003'

Write-Host ''
Write-Host "Cluster running. PIDs: $($p1.Id), $($p2.Id), $($p3.Id)"
Write-Host "Logs: $logdir"
Write-Host 'Data:      data\node1, data\node2, data\node3'
Write-Host 'HTTP API:  http://127.0.0.1:8001  8002  8003'
Write-Host 'Metrics:   http://127.0.0.1:8001/metrics'
Write-Host "Chaos:     $chaos"
Write-Host ''
Write-Host 'An election takes one election timeout (3-6s). Check who won with:'
Write-Host '  curl.exe -s http://127.0.0.1:8001/api/node'
Write-Host ''
Write-Host 'Point the dashboard at this cluster with:'
Write-Host '  $env:RAFT_NODES="node1=http://localhost:8001,node2=http://localhost:8002,node3=http://localhost:8003"; npm run dev'
Write-Host ''
Write-Host 'Press Enter to stop...'

    if (@($p1,$p2,$p3).Where({ $_.HasExited }).Count) { throw "Node exited; inspect $logdir" }
    [void](Read-Host)
}
finally {
    Write-Host 'Stopping cluster...'
    foreach ($p in @($p1, $p2, $p3)) {
        if ($p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue }
    }
    Write-Host 'Stopped.'
}
