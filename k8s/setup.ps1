# One-shot setup of the whole system on Kubernetes (Docker Desktop), for a
# fresh Windows PC: checks the machine, optionally installs the tools, builds
# (or loads) the images, installs metrics-server, deploys k8s/, waits until
# every pod is ready and smoke-tests the site. Safe to run again: each step
# skips what is already done.
#
# Usage (from the repo root, normal PowerShell):
#   powershell -ExecutionPolicy Bypass -File k8s\setup.ps1
#   powershell -ExecutionPolicy Bypass -File k8s\setup.ps1 -Install                   # install missing tools first (Run as administrator)
#   powershell -ExecutionPolicy Bypass -File k8s\setup.ps1 -ImagesTar E:\auction-images.tar   # load images from USB instead of building
#   powershell -ExecutionPolicy Bypass -File k8s\setup.ps1 -Rebuild                   # rebuild images after changing code
#   powershell -ExecutionPolicy Bypass -File k8s\setup.ps1 -Reset                     # delete namespace auction (ALL data) and deploy fresh
#
# Messages are in English on purpose: the Windows 10 console has no Thai font.
param(
    [switch]$Install,
    [string]$ImagesTar = "",
    [switch]$Rebuild,
    [switch]$Reset,
    [switch]$NoOpen
)
# "Continue", not "Stop": in Windows PowerShell 5.1 a native command that
# writes to stderr under 2>$null throws when the preference is Stop. Every
# native call below checks $LASTEXITCODE instead.
$ErrorActionPreference = "Continue"
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root
$ns = "auction"
$started = Get-Date

function Step($n, $text) { Write-Host ""; Write-Host "[$n] $text" -ForegroundColor Cyan }
function Ok($text) { Write-Host "    OK  $text" -ForegroundColor Green }
function Warn($text) { Write-Host "    !!  $text" -ForegroundColor Yellow }
function Fail($text, $fix) {
    Write-Host "    XX  $text" -ForegroundColor Red
    if ($fix) { Write-Host "        Fix: $fix" -ForegroundColor Yellow }
    exit 1
}
function Have($cmd) { [bool](Get-Command $cmd -ErrorAction SilentlyContinue) }
function Run($what) {
    # run a native command line, fail on non-zero exit
    & $what[0] $what[1..($what.Count - 1)]
    if ($LASTEXITCODE -ne 0) { Fail "command failed: $($what -join ' ')" }
}
function RefreshPath {
    $env:Path = [Environment]::GetEnvironmentVariable("Path", "Machine") + ";" + [Environment]::GetEnvironmentVariable("Path", "User")
}

# ---------------------------------------------------------------- 1. machine
Step 1 "Checking this machine"
$ramGB = [math]::Round((Get-CimInstance Win32_ComputerSystem).TotalPhysicalMemory / 1GB)
if ($ramGB -lt 12) { Warn "RAM is $ramGB GB - 16 GB is recommended (3 Kafka brokers + Postgres + Redis + monitoring)" } else { Ok "RAM $ramGB GB" }
$virt = (Get-CimInstance Win32_Processor | Select-Object -First 1).VirtualizationFirmwareEnabled
$hyper = (Get-CimInstance Win32_ComputerSystem).HypervisorPresent
if ($virt -or $hyper) { Ok "CPU virtualization available" } else { Fail "CPU virtualization is disabled" "enable Intel VT-x / AMD-V (SVM) in the BIOS, then reboot" }
$freeGB = [math]::Round((Get-PSDrive ($env:SystemDrive.TrimEnd(':'))).Free / 1GB)
if ($freeGB -lt 20) { Warn "only $freeGB GB free on $env:SystemDrive - images and volumes need about 15 GB" } else { Ok "$freeGB GB free disk" }

# ---------------------------------------------------------------- 2. tools
Step 2 "Checking tools (docker, kubectl, git, node)"
$isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
$missing = @()
if (-not (Have docker)) { $missing += "Docker.DockerDesktop" }
if (-not (Have git)) { $missing += "Git.Git" }
if (-not (Have node)) { $missing += "OpenJS.NodeJS.LTS" }
if ($missing.Count -gt 0) {
    if (-not $Install) { Fail "missing: $($missing -join ', ')" "run again with -Install from PowerShell opened with 'Run as administrator'" }
    if (-not $isAdmin) { Fail "-Install needs administrator rights" "right-click PowerShell -> Run as administrator, then run this script again" }
    if (-not (Have winget)) { Fail "winget not found" "install the tools by hand: docker.com/products/docker-desktop, git-scm.com, nodejs.org" }
    $wslOk = $false
    try { wsl --status *> $null; $wslOk = ($LASTEXITCODE -eq 0) } catch { }
    if (-not $wslOk) {
        Write-Host "    installing WSL2 ..."
        wsl --install --no-distribution
        Warn "WSL2 installed - REBOOT the PC, then run this script again with -Install"
        exit 0
    }
    foreach ($id in $missing) {
        Write-Host "    winget install $id ..."
        winget install -e --id $id --accept-source-agreements --accept-package-agreements
        if ($LASTEXITCODE -ne 0) { Fail "winget could not install $id" }
    }
    RefreshPath
    if ($missing -contains "Docker.DockerDesktop") {
        Warn "Docker Desktop installed. Open it once (accept the terms), enable Kubernetes (step 4 hint below), then run this script again WITHOUT -Install"
        exit 0
    }
}
Ok "docker / git / node found"
$nodeMajor = [int]((node -v).TrimStart('v').Split('.')[0])
if ($nodeMajor -lt 22) { Warn "Node.js $(node -v) - chaos tests need 22 or newer (web demo still works)" }

# ---------------------------------------------------------------- 3. docker engine
Step 3 "Waiting for the Docker engine"
docker info *> $null
if ($LASTEXITCODE -ne 0) {
    $dd = Join-Path $env:ProgramFiles "Docker\Docker\Docker Desktop.exe"
    if (Test-Path $dd) { Write-Host "    starting Docker Desktop ..."; Start-Process $dd }
    $deadline = (Get-Date).AddMinutes(4)
    do { Start-Sleep 5; docker info *> $null } while ($LASTEXITCODE -ne 0 -and (Get-Date) -lt $deadline)
    if ($LASTEXITCODE -ne 0) { Fail "Docker engine did not start in 4 minutes" "open Docker Desktop and wait for 'Engine running' (first start asks you to accept the terms)" }
}
Ok "Docker engine running"

# ---------------------------------------------------------------- 4. kubernetes
Step 4 "Waiting for Kubernetes (docker-desktop)"
$ctx = kubectl config get-contexts -o name 2>$null
if (-not ($ctx -contains "docker-desktop")) {
    Fail "Kubernetes is not enabled in Docker Desktop" "Docker Desktop -> Settings -> Kubernetes -> Enable Kubernetes (choose kubeadm) -> Apply & restart, wait for 'Kubernetes running', then run this script again"
}
kubectl config use-context docker-desktop | Out-Null
$deadline = (Get-Date).AddMinutes(5)
do {
    $ready = kubectl get nodes --no-headers 2>$null | Select-String " Ready "
    if (-not $ready) { Start-Sleep 5 }
} while (-not $ready -and (Get-Date) -lt $deadline)
if (-not $ready) { Fail "the Kubernetes node is not Ready after 5 minutes" "Docker Desktop -> Settings -> Kubernetes -> Reset Kubernetes Cluster" }
Ok "node docker-desktop Ready"

# compose uses the same host ports (8080, 3000, 9090)
$composeUp = docker compose -f deploy/docker-compose.yml ps -q 2>$null
if ($composeUp) {
    Write-Host "    stopping the docker compose stack (it uses the same ports; its data is kept) ..."
    docker compose -f deploy/docker-compose.yml stop | Out-Null
}

# ---------------------------------------------------------------- 5. images
Step 5 "Images"
$appImages = @(
    @{ tag = "auction-api:dev"; file = "deploy/Dockerfile.api"; deploy = "api-server" },
    @{ tag = "auction-worker:dev"; file = "deploy/Dockerfile.worker"; deploy = "bid-worker" },
    @{ tag = "auction-frontend:dev"; file = "deploy/Dockerfile.frontend"; deploy = "frontend" }
)
if ($ImagesTar) {
    if (-not (Test-Path $ImagesTar)) { Fail "file not found: $ImagesTar" }
    Write-Host "    docker load -i $ImagesTar (a few minutes) ..."
    Run @("docker", "load", "-i", $ImagesTar)
}
$rebuilt = @()
foreach ($img in $appImages) {
    docker image inspect $img.tag *> $null
    $exists = ($LASTEXITCODE -eq 0)
    if ($exists -and -not $Rebuild) { Ok "$($img.tag) already built"; continue }
    Write-Host "    building $($img.tag) ..."
    Run @("docker", "build", "-f", $img.file, "-t", $img.tag, ".")
    Ok "$($img.tag) built"
    $rebuilt += "deployment/" + $img.deploy
}
# k6 runs as a Job inside the cluster; pull it now so the first demo isn't slow
docker image inspect grafana/k6:2.1.0 *> $null
if ($LASTEXITCODE -ne 0) { Write-Host "    pulling grafana/k6:2.1.0 ..."; Run @("docker", "pull", "grafana/k6:2.1.0") }
Ok "grafana/k6:2.1.0 present"

# ---------------------------------------------------------------- 6. metrics-server
Step 6 "metrics-server (HPA needs it to read CPU)"
kubectl -n kube-system get deployment metrics-server *> $null
if ($LASTEXITCODE -ne 0) {
    Run @("kubectl", "apply", "-f", "https://github.com/kubernetes-sigs/metrics-server/releases/download/v0.7.2/components.yaml")
}
$msArgs = kubectl -n kube-system get deployment metrics-server -o jsonpath="{.spec.template.spec.containers[0].args}"
if ($msArgs -notmatch "kubelet-insecure-tls") {
    Run @("kubectl", "-n", "kube-system", "patch", "deployment", "metrics-server", "--type=json", "--patch-file", "k8s/metrics-server-patch.json")
}
Ok "metrics-server installed"

# ---------------------------------------------------------------- 7. deploy
Step 7 "Deploying k8s/ to namespace $ns"
if ($Reset) {
    Warn "-Reset: deleting namespace $ns and ALL its data ..."
    kubectl delete namespace $ns --ignore-not-found --wait=true
}
# A Job's pod template can't be changed in place, so an old finished
# kafka-init would make apply fail after kafka.yaml changes. It is idempotent:
# delete it and let apply run it again.
kubectl -n $ns delete job kafka-init --ignore-not-found | Out-Null
Run @("kubectl", "apply", "-k", "k8s")
# the tag stays :dev, so pods already running would keep the old image
if ($rebuilt.Count -gt 0 -and -not $Reset) {
    foreach ($d in $rebuilt) {
        kubectl -n $ns get $d *> $null
        if ($LASTEXITCODE -eq 0) { kubectl -n $ns rollout restart $d | Out-Null; Write-Host "    restarted $d to pick up the new image" }
    }
}

Write-Host "    waiting for pods (first start pulls Kafka/Postgres/Grafana images: can take 5-10 minutes) ..."
$waits = @(
    "statefulset/postgres", "statefulset/redis", "statefulset/seaweedfs", "statefulset/kafka",
    "deployment/api-server", "deployment/bid-worker", "deployment/frontend", "deployment/prometheus", "deployment/grafana"
)
foreach ($w in $waits) {
    kubectl -n $ns rollout status $w --timeout=600s | Out-Null
    if ($LASTEXITCODE -ne 0) { Fail "$w did not become ready" "kubectl -n $ns get pods   then   kubectl -n $ns describe pod <name>   (see 'Troubleshooting' in k8s/README.md)" }
    Ok $w
}
kubectl -n $ns wait --for=condition=complete job/kafka-init --timeout=300s | Out-Null
if ($LASTEXITCODE -ne 0) { Fail "job/kafka-init did not finish" "kubectl -n $ns logs job/kafka-init" }
Ok "job/kafka-init completed"
# bids are keyed by item onto 6 partitions (TC-16 checks this). kafka-init
# grows a topic that was auto-created with fewer; if it did, restart the
# producer and consumer so they use all 6 right away.
$initLog = kubectl -n $ns logs job/kafka-init 2>$null
if ($initLog -match "grew bid-requests") {
    kubectl -n $ns rollout restart deployment/api-server deployment/bid-worker | Out-Null
    kubectl -n $ns rollout status deployment/api-server --timeout=300s | Out-Null
    kubectl -n $ns rollout status deployment/bid-worker --timeout=300s | Out-Null
    Warn "bid-requests had fewer than 6 partitions - grown to 6, api-server and bid-worker restarted"
}
$parts = (kubectl -n $ns exec kafka-0 -- /opt/kafka/bin/kafka-topics.sh --bootstrap-server localhost:9092 --describe --topic bid-requests 2>$null | Select-String "PartitionCount:\s*(\d+)").Matches.Groups[1].Value
if ($parts -ne "6") { Fail "bid-requests has '$parts' partitions, expected 6" "kubectl -n $ns logs job/kafka-init" }
Ok "topic bid-requests has 6 partitions"
# bid-worker must actually own all 6 partitions. On a fresh, slower machine its
# consumer has been seen joining the group but never getting them: bids then
# vanish without an error and items never close. It restarts itself after
# ~30s (worker/probe.go), but checking here means the demo starts healthy.
function Get-OwnedPartitions {
    $out = kubectl -n $ns exec kafka-0 -- /opt/kafka/bin/kafka-consumer-groups.sh --bootstrap-server localhost:9092 --describe --group bid-worker 2>$null
    @($out | Where-Object { $_ -match "\sbid-requests\s" } | Where-Object { ($_ -split "\s+")[6] -notin @("-", "") }).Count
}
function Wait-WorkerOwnsPartitions([int]$seconds) {
    $deadline = (Get-Date).AddSeconds($seconds)
    do {
        $owned = Get-OwnedPartitions
        if ($owned -eq 6) { return $true }
        Start-Sleep 3
    } while ((Get-Date) -lt $deadline)
    return $false
}
if (-not (Wait-WorkerOwnsPartitions 60)) {
    Warn "bid-worker owns $(Get-OwnedPartitions) of 6 partitions - restarting it"
    kubectl -n $ns rollout restart deployment/bid-worker | Out-Null
    kubectl -n $ns rollout status deployment/bid-worker --timeout=300s | Out-Null
    if (-not (Wait-WorkerOwnsPartitions 90)) { Fail "bid-worker still does not own all 6 bid-requests partitions" "kubectl -n $ns logs deploy/bid-worker --tail=50" }
}
Ok "bid-worker reads all 6 partitions"

# ---------------------------------------------------------------- 8. smoke test
Step 8 "Smoke test"
$deadline = (Get-Date).AddMinutes(2)
$web = $null
do {
    try { $web = Invoke-WebRequest -UseBasicParsing -TimeoutSec 5 http://localhost:8080/ } catch { Start-Sleep 3 }
} while (-not $web -and (Get-Date) -lt $deadline)
if (-not $web) { Fail "http://localhost:8080 does not answer" "another program may hold port 8080:  Get-NetTCPConnection -LocalPort 8080 -State Listen" }
Ok "web page http://localhost:8080 ($($web.StatusCode))"
$login = $null
do {
    try {
        $login = Invoke-RestMethod -Method Post -Uri http://localhost:8080/api/auth/login -ContentType "application/json" -Body '{"email":"seller@example.com","password":"password123"}' -TimeoutSec 5
    } catch { Start-Sleep 3 }
} while (-not $login -and (Get-Date) -lt $deadline)
if (-not $login.token) { Fail "demo login failed (api-server or Postgres not ready)" "kubectl -n $ns logs deploy/api-server --tail=30" }
Ok "API login as seller@example.com"
try { Invoke-WebRequest -UseBasicParsing -TimeoutSec 5 http://localhost:3000/api/health | Out-Null; Ok "Grafana http://localhost:3000" } catch { Warn "Grafana not answering yet - try again in a minute" }

$hpa = ""
$deadline = (Get-Date).AddMinutes(3)
do {
    $hpa = kubectl -n $ns get hpa api-server -o jsonpath="{.status.currentMetrics[0].resource.current.averageUtilization}" 2>$null
    if (-not $hpa) { Start-Sleep 5 }
} while (-not $hpa -and (Get-Date) -lt $deadline)
if ($hpa) { Ok "HPA reads CPU ($hpa% of target 50%)" } else { Warn "HPA still shows <unknown> - metrics-server needs another minute or two" }

# ---------------------------------------------------------------- done
$mins = [math]::Round(((Get-Date) - $started).TotalMinutes, 1)
Write-Host ""
Write-Host "READY in $mins min" -ForegroundColor Green
Write-Host "  Web        http://localhost:8080   seller@example.com / password123   bidder@example.com / password123"
Write-Host "  Grafana    http://localhost:3000   admin / admin  -> Dashboards -> Auction - Kubernetes Scaling"
Write-Host "  Prometheus http://localhost:9090"
Write-Host "  pgAdmin    kubectl -n $ns port-forward svc/postgres 5433:5432   (keep it open), then"
Write-Host "             docker compose -f deploy/docker-compose.yml up -d --no-deps pgadmin  -> http://localhost:5050"
Write-Host "  Status     kubectl -n $ns get pods,hpa"
if (-not $NoOpen) { Start-Process "http://localhost:8080"; Start-Process "http://localhost:3000" }
