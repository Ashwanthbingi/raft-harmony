<#
.SYNOPSIS
    One-command verification for the whole stack (Windows / PowerShell).

.DESCRIPTION
    Runs Go, frontend and Compose configuration checks from the repository root.

    It deliberately does NOT stop at the first failure — the point is to get a
    complete picture of what is broken in a single run.

.EXAMPLE
    .\scripts\verify.ps1
    .\scripts\verify.ps1 -SkipIntegration
    .\scripts\verify.ps1 -Race
#>
[CmdletBinding()]
param(
    [switch]$SkipFrontend,
    [switch]$SkipIntegration,
    [switch]$SkipDocker,
    [switch]$Race,
    [string]$Timeout = "25m"
)

$ErrorActionPreference = "Continue"

$root = Split-Path -Parent $PSScriptRoot
Set-Location $root

$steps = [System.Collections.Generic.List[object]]::new()
$failures = 0

function Invoke-Step {
    param([string]$Name, [string]$Exe, [string[]]$Arguments)

    Write-Host ""
    Write-Host "=== $Name ===" -ForegroundColor Blue
    Write-Host "`$ $Exe $($Arguments -join ' ')" -ForegroundColor Blue

    & $Exe @Arguments
     $code = if ($?) { 0 } elseif ($LASTEXITCODE) { $LASTEXITCODE } else { 1 }

    if ($code -eq 0) {
        $script:steps.Add([pscustomobject]@{ Name = $Name; Result = "PASS"; Detail = "" })
        Write-Host "--- $Name`: PASS ---" -ForegroundColor Green
    } else {
        $script:steps.Add([pscustomobject]@{ Name = $Name; Result = "FAIL"; Detail = "exit $code" })
        $script:failures++
        Write-Host "--- $Name`: FAIL (exit $code) ---" -ForegroundColor Red
    }
}

function Add-Skip {
    param([string]$Name, [string]$Reason)
    $script:steps.Add([pscustomobject]@{ Name = $Name; Result = "SKIP"; Detail = $Reason })
    Write-Host "SKIP $Name`: $Reason" -ForegroundColor Yellow
}

function Test-Command {
    param([string]$Name)
    return [bool](Get-Command $Name -ErrorAction SilentlyContinue)
}

Write-Host "Raft KV store verification"
Write-Host "repository: $root"
Write-Host (Get-Date)

# ---------------------------------------------------------------------------
# Go: build, vet, unit tests, integration tests
# ---------------------------------------------------------------------------
if (-not (Test-Command "go")) {
    $failures++
    Add-Skip "go build"              "go is not installed or not on PATH"
    Add-Skip "go vet"                "go is not installed or not on PATH"
    Add-Skip "go test (unit)"        "go is not installed or not on PATH"
    Add-Skip "go test (integration)" "go is not installed or not on PATH"
} else {
    Write-Host "go: $(go version)"

    # Build the package, not cmd/node/main.go: cmd/node also contains api.go and
    # the integration test harness, and the single-file form fails to compile.
    Invoke-Step "go build" "go" @("build", "./...")

    # vet catches printf verb mismatches in the many status log lines and lost
    # lock copies, which are the mistakes that cost the most time here.
    Invoke-Step "go vet" "go" @("vet", "./...")

    # -short skips everything that starts a cluster, leaving the unit tests.
    Invoke-Step "go test (unit)" "go" @("test", "-short", "./...")

    if ($SkipIntegration) {
        Add-Skip "go test (integration)" "-SkipIntegration"
    } else {
        # These start real three-node clusters in-process and wait on real
        # election timeouts (3-6s each), so the timeout is generous by necessity.
        # Named $testArgs, not $args: $args is an automatic variable.
        $testArgs = @("test")
        if ($Race) { $testArgs += "-race" }
        $testArgs += @("-v", "-timeout", $Timeout, "./...")
        Invoke-Step "go test (integration)" "go" $testArgs
    }
}

# ---------------------------------------------------------------------------
# Frontend: type check and production build
# ---------------------------------------------------------------------------
if ($SkipFrontend) {
    Add-Skip "frontend typecheck" "-SkipFrontend"
    Add-Skip "frontend build"     "-SkipFrontend"
} elseif (-not (Test-Command "npm.cmd")) {
    $failures++
    Add-Skip "frontend typecheck" "npm is not installed or not on PATH"
    Add-Skip "frontend build"     "npm is not installed or not on PATH"
} else {
    Write-Host ""
    Write-Host "npm: $(npm.cmd --version)"
    if (-not (Test-Path "node_modules")) {
        Invoke-Step "npm ci" "npm.cmd" @("ci", "--legacy-peer-deps")
    }
    # tsc is invoked through node directly rather than through the .bin shim.
    Invoke-Step "frontend typecheck" "node" @("node_modules/typescript/bin/tsc", "--noEmit", "-p", "tsconfig.json")
    Invoke-Step "frontend tests" "npm.cmd" @("test")
    Invoke-Step "frontend lint" "npm.cmd" @("run", "lint")
    Invoke-Step "frontend build" "npm.cmd" @("run", "build")
}

# ---------------------------------------------------------------------------
# Docker configuration
# ---------------------------------------------------------------------------
if ($SkipDocker) {
    Add-Skip "docker config" "-SkipDocker"
} elseif (-not (Test-Command "docker")) {
    $failures++
    Add-Skip "docker config" "docker is not installed or not on PATH"
} else {
    Invoke-Step "compose base" "docker" @("compose","config","-q")
    Invoke-Step "compose dev" "docker" @("compose","-f","docker-compose.dev.yml","config","-q")
    Invoke-Step "compose monitoring" "docker" @("compose","-f","docker-compose.yml","-f","docker-compose-monitoring.yml","config","-q")
}

# ---------------------------------------------------------------------------
# Summary
# ---------------------------------------------------------------------------
Write-Host ""
Write-Host "================= SUMMARY ================="
foreach ($s in $steps) {
    switch ($s.Result) {
        "PASS" { Write-Host ("  PASS     " + $s.Name) -ForegroundColor Green }
        "SKIP" { Write-Host ("  SKIP     " + $s.Name + " (" + $s.Detail + ")") -ForegroundColor Yellow }
        default { Write-Host ("  FAIL     " + $s.Name + " - " + $s.Detail) -ForegroundColor Red }
    }
}
Write-Host "==========================================="

if ($failures -gt 0) {
    Write-Host "$failures step(s) failed." -ForegroundColor Red
    Write-Host ""
    Write-Host "Paste the failing output back and it can be fixed directly."
    exit 1
}

Write-Host "Everything that could run, passed." -ForegroundColor Green
Write-Host ""
Write-Host "Next, run the stack for real:"
Write-Host "  docker compose up --build            # cluster + dashboard on :8080"
Write-Host "  .\scripts\start_cluster.ps1          # or run the three nodes locally"
exit 0
