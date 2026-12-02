param(
  [string]$Fnpack = '',
  [Parameter(Mandatory=$true)][string]$RuntimeDir,
  [string]$Platform = 'all',
  [string]$Key = '',
  [string]$Cert = '',
  [switch]$NoSign
)
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot -Parent
if (-not $Fnpack) {
  $localFnpack = Join-Path $root '.tools\fnpack.exe'
  $Fnpack = if (Test-Path $localFnpack) { $localFnpack } else { 'fnpack' }
}
Push-Location (Join-Path $root 'frontend')
try {
  npm ci
  if ($LASTEXITCODE) { throw 'npm ci failed' }
  npm run typecheck
  if ($LASTEXITCODE) { throw 'frontend typecheck failed' }
  npm run build
  if ($LASTEXITCODE) { throw 'frontend build failed' }
} finally { Pop-Location }
Push-Location $root
try {
  Copy-Item -Path 'frontend/dist/*' -Destination 'internal/web/dist' -Recurse -Force
  go test ./...
  if ($LASTEXITCODE) { throw 'Go tests failed' }
  $pkgArgs = @('run', './cmd/package', '--fnpack', $Fnpack, '--runtime-dir', $RuntimeDir, '--platform', $Platform)
  if ($Key) { $pkgArgs += @('--key', $Key) }
  if ($Cert) { $pkgArgs += @('--cert', $Cert) }
  if ($NoSign) { $pkgArgs += '--nosign' }
  go @pkgArgs
  if ($LASTEXITCODE) { throw 'FPK build failed' }
} finally { Pop-Location }
