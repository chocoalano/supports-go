# Start one service on this PC only (127.0.0.1), for trying the package out. Not a production
# configuration.
#
#   .\run.ps1 speech
#   .\run.ps1 ocr
#   .\run.ps1 face -AcceptModelLicenseRisk
#
# -AcceptModelLicenseRisk records that you accept running face models whose training-data terms are
# not verified. It does not license them. Without it face requests are refused.
param(
    [Parameter(Mandatory)][ValidateSet('face', 'speech', 'ocr')][string]$Role,
    [switch]$AcceptModelLicenseRisk,
    [int]$Port = 0
)
$ErrorActionPreference = 'Stop'

if ($Port -eq 0) { $Port = @{ face = 8001; speech = 8002; ocr = 8003 }[$Role] }
$models = Join-Path $PSScriptRoot 'models'

# The file each set of models writes last: without it the set is fetched (and checked) now.
$marker = @{
    face   = 'face\face_recognition_sface_2021dec.onnx'
    ocr    = 'ocr\tessdata\osd.traineddata'
    speech = 'tts\SHA256SUMS'
}[$Role]
if (-not (Test-Path (Join-Path $models $marker))) {
    & (Join-Path $PSScriptRoot 'get-models.ps1') $Role
}

function New-Secret {
    $bytes = New-Object byte[] 32
    [System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
    -join ($bytes | ForEach-Object { $_.ToString('x2') })
}

# A new key every start; nothing is written to disk.
$key = New-Secret
$env:FSA_API_KEYS = "trial:$key"
$env:FSA_LISTEN_ADDR = "127.0.0.1:$Port"
$env:FSA_CORS_ORIGINS = "http://127.0.0.1:$Port"

switch ($Role) {
    'face' {
        $env:FSA_CHALLENGE_SECRET = New-Secret
        $env:FSA_FACE_MODEL_DIR = Join-Path $models 'face'
        if ($AcceptModelLicenseRisk) {
            $env:FSA_FACE_MODEL_LICENSE_ACK = 'yunet-2023mar+sface-2021dec:training-data-terms-unverified-i-accept-the-risk'
        }
        else {
            Write-Warning 'Face requests will be refused: run again with -AcceptModelLicenseRisk to allow them.'
        }
    }
    'speech' {
        # onnxruntime.dll of speech-to-text is Microsoft's build, which needs Microsoft's C++ runtime.
        foreach ($dll in 'msvcp140.dll', 'msvcp140_1.dll', 'vcruntime140.dll', 'vcruntime140_1.dll') {
            if (-not (Test-Path (Join-Path "$env:SystemRoot\System32" $dll))) {
                throw "Microsoft Visual C++ Redistributable (x64) is missing ($dll). It is free from Microsoft: https://aka.ms/vs/17/release/vc_redist.x64.exe"
            }
        }
        $env:FSA_STT_ENABLED = 'true'
        $env:FSA_STT_MODEL = 'small'
        $env:FSA_STT_MODEL_ROOT = Join-Path $models 'stt'
        $env:FSA_STT_HELPER_BINARY = Join-Path $PSScriptRoot 'native\stt\fsa-stt-helper.exe'
        if (-not $env:FSA_STT_DEFAULT_LANGUAGE) { $env:FSA_STT_DEFAULT_LANGUAGE = 'id' }
        if (-not $env:FSA_STT_ALLOWED_LANGUAGES) { $env:FSA_STT_ALLOWED_LANGUAGES = 'id,en' }
        $env:FSA_TTS_ENABLED = 'true'
        $env:FSA_TTS_PROVIDER = 'offline'
        $env:FSA_TTS_OFFLINE_COMMAND = Join-Path $PSScriptRoot 'native\tts\fsa-tts-helper.exe'
        $env:FSA_TTS_OFFLINE_MODEL_DIR = Join-Path $models 'tts'
        $env:FSA_FFMPEG_BINARY = Join-Path $PSScriptRoot 'ffmpeg\ffmpeg.exe'
        $env:FSA_FFPROBE_BINARY = Join-Path $PSScriptRoot 'ffmpeg\ffprobe.exe'
    }
    'ocr' {
        $env:FSA_OCR_ENABLED = 'true'
        $env:FSA_OCR_TESSERACT_BINARY = Join-Path $PSScriptRoot 'tesseract\tesseract.exe'
        $env:FSA_OCR_TESSDATA_DIR = Join-Path $models 'ocr\tessdata'
        $env:FSA_OCR_DEFAULT_LANGUAGES = 'ind,eng'
        $env:FSA_OCR_ALLOWED_LANGUAGES = 'ind,eng'
        # As a JSON list, so that a comma or a space in the folder's name stays part of the path.
        $worker = (Join-Path $PSScriptRoot 'native\pdfium\fsa-pdfium-worker.exe').Replace('\', '/')
        $env:FSA_OCR_PDF_WORKER_COMMAND = '["' + $worker + '"]'
    }
}

Write-Host ""
Write-Host "Demo page : http://127.0.0.1:$Port/demo"
Write-Host "API docs  : http://127.0.0.1:$Port/docs"
Write-Host "API key   : $key"
Write-Host "Stop with Ctrl+C."
Write-Host ""
& (Join-Path $PSScriptRoot 'fsa.exe') --role $Role
