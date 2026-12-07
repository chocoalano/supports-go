# Start the face service on this PC only (127.0.0.1), for trying it out.
#
#   .\run-face.ps1 -AcceptModelLicenseRisk
#
# -AcceptModelLicenseRisk records that you accept running models whose training-data terms are not
# verified. It does not license them. Without it the service starts but refuses face requests.
param(
    [switch]$AcceptModelLicenseRisk,
    [int]$Port = 8001
)
$ErrorActionPreference = 'Stop'

if (-not (Test-Path (Join-Path $PSScriptRoot 'models\face\face_recognition_sface_2021dec.onnx'))) {
    & (Join-Path $PSScriptRoot 'get-models.ps1')
}

function New-Secret {
    $bytes = New-Object byte[] 32
    [System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
    -join ($bytes | ForEach-Object { $_.ToString('x2') })
}

# A new key every start; nothing is written to disk.
$key = New-Secret
$env:FSA_API_KEYS = "trial:$key"
$env:FSA_CHALLENGE_SECRET = New-Secret
$env:FSA_LISTEN_ADDR = "127.0.0.1:$Port"
$env:FSA_FACE_MODEL_DIR = Join-Path $PSScriptRoot 'models\face'
$env:FSA_CORS_ORIGINS = "http://127.0.0.1:$Port"
if ($AcceptModelLicenseRisk) {
    $env:FSA_FACE_MODEL_LICENSE_ACK = 'yunet-2023mar+sface-2021dec:training-data-terms-unverified-i-accept-the-risk'
}
else {
    Write-Warning 'Face requests will be refused: run again with -AcceptModelLicenseRisk to allow them.'
}

Write-Host ""
Write-Host "Demo page : http://127.0.0.1:$Port/demo"
Write-Host "API docs  : http://127.0.0.1:$Port/docs"
Write-Host "API key   : $key"
Write-Host "Stop with Ctrl+C."
Write-Host ""
& (Join-Path $PSScriptRoot 'fsa.exe') --role face
