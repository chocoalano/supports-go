# Download the models into .\models, each checked against models.sha256. Files already there and
# correct are not downloaded again.
#
#   .\get-models.ps1 [face] [ocr] [speech]      (default: all three)
#
# The face models' training-data terms are not verified, and the voice model is under OpenRAIL-M,
# which has use restrictions: both need a legal decision.
param([Parameter(ValueFromRemainingArguments)][string[]]$Sets)
$ErrorActionPreference = 'Stop'
if (-not $Sets) { $Sets = 'face', 'ocr', 'speech' }

# Windows' own curl and tar (Windows 10 1803 or later).
$curl = Join-Path $env:SystemRoot 'System32\curl.exe'
$tar = Join-Path $env:SystemRoot 'System32\tar.exe'
$models = Join-Path $PSScriptRoot 'models'
$manifests = Join-Path $PSScriptRoot 'model-manifests'
$sums = @{}
foreach ($line in Get-Content (Join-Path $PSScriptRoot 'models.sha256')) {
    if ($line -match '^([0-9a-f]+)\s+(\S+)$') { $sums[$Matches[2]] = $Matches[1] }
}

$zoo = 'https://media.githubusercontent.com/media/opencv/opencv_zoo/48b10fa505aeb51fbd127fc60a5c660040e823b7/models'
$tessdata = 'https://raw.githubusercontent.com/tesseract-ocr/tessdata_fast/4.1.0'
$whisper = 'https://huggingface.co/Systran/faster-whisper-small/resolve/536b0662742c02347bc0e980a01041f333bce120'
$vad = 'https://raw.githubusercontent.com/SYSTRAN/faster-whisper/v1.2.1/faster_whisper/assets/silero_vad_v6.onnx'
$voices = 'https://github.com/k2-fsa/sherpa-onnx/releases/download/tts-models/sherpa-onnx-supertonic-3-tts-int8-2026-05-11.tar.bz2'
$voicesSha = '82fa96f91c4ef8abaae3a14a3f4153facf88bed821d1f7331cec2700f432c427'
$voiceLicense = 'https://huggingface.co/Supertone/supertonic-3/resolve/3cadd1ee6394adea1bd021217a0e650ede09a323/LICENSE'

# Not Get-FileHash: Windows PowerShell started from PowerShell 7 inherits its module path and then
# does not find it.
function Get-Sha256([string]$path) {
    $sha = [System.Security.Cryptography.SHA256]::Create()
    $stream = [IO.File]::OpenRead($path)
    try { -join ($sha.ComputeHash($stream) | ForEach-Object { $_.ToString('x2') }) }
    finally { $stream.Dispose(); $sha.Dispose() }
}

function Test-Model([string]$name) {
    $path = Join-Path $models $name
    (Test-Path $path) -and ((Get-Sha256 $path) -eq $sums[$name])
}

function Save-Url([string]$url, [string]$path) {
    & $curl -fsSL --retry 3 -o $path $url
    if ($LASTEXITCODE -ne 0) { throw "download failed (curl $LASTEXITCODE): $url" }
}

function Get-Model([string]$name, [string]$url) {
    if (Test-Model $name) { return }
    Write-Host "downloading $name"
    $path = Join-Path $models $name
    New-Item -ItemType Directory -Force (Split-Path $path) | Out-Null
    Save-Url $url "$path.part"
    Move-Item -Force "$path.part" $path
    if (-not (Test-Model $name)) {
        Remove-Item $path
        throw "checksum mismatch: $name"
    }
}

function Get-FaceModels {
    Get-Model 'face/face_detection_yunet_2023mar.onnx' "$zoo/face_detection_yunet/face_detection_yunet_2023mar.onnx"
    Get-Model 'face/face_recognition_sface_2021dec.onnx' "$zoo/face_recognition_sface/face_recognition_sface_2021dec.onnx"
}

function Get-OcrModels {
    foreach ($language in 'eng', 'ind', 'osd') {
        Get-Model "ocr/tessdata/$language.traineddata" "$tessdata/$language.traineddata"
    }
}

function Get-SpeechModels {
    foreach ($file in 'config.json', 'model.bin', 'tokenizer.json', 'vocabulary.txt') {
        Get-Model "stt/small/$file" "$whisper/$file"
    }
    Get-Model 'stt/small/silero_vad_v6.onnx' $vad
    Copy-Item (Join-Path $manifests 'stt\small\model_manifest.json'), (Join-Path $manifests 'stt\small\SHA256SUMS') (Join-Path $models 'stt\small')

    $onnx = 'duration_predictor.int8.onnx', 'text_encoder.int8.onnx', 'vector_estimator.int8.onnx', 'vocoder.int8.onnx'
    $packed = $onnx + 'tts.json', 'unicode_indexer.bin', 'voice.bin'
    $voice = Join-Path $models 'tts\supertonic-3'
    $missing = @($packed + 'LICENSE.sample-code-MIT' | Where-Object { -not (Test-Model "tts/supertonic-3/$_") })
    if ($missing.Count -gt 0) {
        Write-Host 'downloading the voice model'
        $work = Join-Path ([IO.Path]::GetTempPath()) ([IO.Path]::GetRandomFileName())
        New-Item -ItemType Directory $work | Out-Null
        try {
            $archive = Join-Path $work 'voices.tar.bz2'
            Save-Url $voices $archive
            if ((Get-Sha256 $archive) -ne $voicesSha) { throw 'checksum mismatch: the voice model archive' }
            & $tar -xjf $archive -C $work
            if ($LASTEXITCODE -ne 0) { throw "could not unpack the voice model (tar $LASTEXITCODE)" }
            $from = Join-Path $work 'sherpa-onnx-supertonic-3-tts-int8-2026-05-11'
            New-Item -ItemType Directory -Force $voice | Out-Null
            foreach ($file in $packed) { Copy-Item (Join-Path $from $file) (Join-Path $voice $file) }
            Copy-Item (Join-Path $from 'LICENSE') (Join-Path $voice 'LICENSE.sample-code-MIT')
        }
        finally { Remove-Item -Recurse -Force $work }
    }
    Get-Model 'tts/supertonic-3/LICENSE.model-OpenRAIL-M' $voiceLicense
    foreach ($file in $packed + 'LICENSE.sample-code-MIT') {
        if (-not (Test-Model "tts/supertonic-3/$file")) { throw "checksum mismatch: tts/supertonic-3/$file" }
    }
    Copy-Item (Join-Path $manifests 'tts\SHA256SUMS') (Join-Path $models 'tts\SHA256SUMS')
}

New-Item -ItemType Directory -Force $models | Out-Null
foreach ($set in $Sets) {
    switch ($set) {
        'face' { Get-FaceModels }
        'ocr' { Get-OcrModels }
        'speech' { Get-SpeechModels }
        default { throw "unknown model set: $set (face, ocr, speech)" }
    }
}
Write-Host "models are in $models"
