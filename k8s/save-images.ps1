# Saves every image the cluster needs into one .tar so another PC (e.g. a
# university lab machine with slow internet) can load them from a USB stick
# instead of building/pulling:   k8s\setup.ps1 -ImagesTar E:\auction-images.tar
#
# Usage (on a machine where k8s\setup.ps1 already ran):
#   powershell -ExecutionPolicy Bypass -File k8s\save-images.ps1 -Out E:\auction-images.tar
param([string]$Out = "auction-images.tar")

$images = @(
    "auction-api:dev", "auction-worker:dev", "auction-frontend:dev",
    "busybox:1.36", "apache/kafka:3.7.1", "postgres:16-alpine", "redis:7-alpine",
    "chrislusf/seaweedfs:3.97", "prom/prometheus:v2.54.1", "grafana/grafana:11.2.0",
    "grafana/k6:2.1.0", "registry.k8s.io/metrics-server/metrics-server:v0.7.2"
)
foreach ($img in $images) {
    docker image inspect $img *> $null
    if ($LASTEXITCODE -eq 0) { continue }
    if ($img -like "auction-*") {
        Write-Host "$img is missing - run k8s\setup.ps1 first (it builds the app images)" -ForegroundColor Red
        exit 1
    }
    Write-Host "pulling $img ..."
    docker pull $img
    if ($LASTEXITCODE -ne 0) { Write-Host "could not pull $img" -ForegroundColor Red; exit 1 }
}
Write-Host "saving $($images.Count) images to $Out (several minutes, about 2-3 GB) ..."
docker save -o $Out @images
if ($LASTEXITCODE -ne 0) { Write-Host "docker save failed" -ForegroundColor Red; exit 1 }
$gb = [math]::Round((Get-Item $Out).Length / 1GB, 2)
Write-Host "done: $Out ($gb GB)" -ForegroundColor Green
