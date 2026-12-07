# Download the two face models from the OpenCV Zoo into .\models\face and check their SHA-256.
# Their training-data terms are not verified; see run-face.ps1.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

$base = 'https://media.githubusercontent.com/media/opencv/opencv_zoo/48b10fa505aeb51fbd127fc60a5c660040e823b7/models'
$models = @(
    @{ Name = 'face_detection_yunet_2023mar.onnx'; Folder = 'face_detection_yunet'
       Sha256 = '8f2383e4dd3cfbb4553ea8718107fc0423210dc964f9f4280604804ed2552fa4' }
    @{ Name = 'face_recognition_sface_2021dec.onnx'; Folder = 'face_recognition_sface'
       Sha256 = '0ba9fbfa01b5270c96627c4ef784da859931e02f04419c829e83484087c34e79' }
)

$target = Join-Path $PSScriptRoot 'models\face'
New-Item -ItemType Directory -Force $target | Out-Null
foreach ($model in $models) {
    $file = Join-Path $target $model.Name
    if (-not (Test-Path $file) -or (Get-FileHash $file -Algorithm SHA256).Hash -ne $model.Sha256) {
        Write-Host "downloading $($model.Name)"
        Invoke-WebRequest -Uri "$base/$($model.Folder)/$($model.Name)" -OutFile $file -UseBasicParsing
    }
    $got = (Get-FileHash $file -Algorithm SHA256).Hash
    if ($got -ne $model.Sha256) {
        Remove-Item $file
        throw "checksum mismatch for $($model.Name): $got"
    }
    Write-Host "ok $($model.Name)"
}
