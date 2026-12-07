# Run the packaged service on a PATH that holds nothing but Windows, so that a missing DLL shows,
# and check that the models load and answer.
param([Parameter(Mandatory)][string]$Package)
$ErrorActionPreference = 'Stop'

$env:PATH = "$env:SystemRoot\System32;$env:SystemRoot"
Set-Location $Package
& .\get-models.ps1

$env:FSA_API_KEYS = 'ci:ci-smoke-key'
$env:FSA_CHALLENGE_SECRET = 'ci-only'
$env:FSA_LISTEN_ADDR = '127.0.0.1:18199'
$env:FSA_FACE_MODEL_DIR = Join-Path (Get-Location) 'models\face'
$env:FSA_FACE_MODEL_LICENSE_ACK = 'yunet-2023mar+sface-2021dec:training-data-terms-unverified-i-accept-the-risk'
$server = Start-Process -FilePath .\fsa.exe -ArgumentList '--role', 'face' -PassThru -NoNewWindow `
    -RedirectStandardOutput server.out.log -RedirectStandardError server.err.log
try {
    $health = $null
    foreach ($i in 1..60) {
        Start-Sleep -Milliseconds 500
        if ($server.HasExited) { throw "fsa.exe exited with code $($server.ExitCode)" }
        try { $health = Invoke-RestMethod http://127.0.0.1:18199/api/v1/health; break } catch { }
    }
    if (-not $health) { throw 'no answer from /api/v1/health' }
    Write-Host "health: $($health | ConvertTo-Json -Compress)"

    # A plain grey picture: the engine must load, look at it, and find no face.
    Add-Type -AssemblyName System.Drawing
    $bitmap = New-Object System.Drawing.Bitmap 640, 480
    $graphics = [System.Drawing.Graphics]::FromImage($bitmap)
    $graphics.Clear([System.Drawing.Color]::Gray)
    $blank = Join-Path (Get-Location) 'blank.jpg'
    $bitmap.Save($blank, [System.Drawing.Imaging.ImageFormat]::Jpeg)
    $graphics.Dispose(); $bitmap.Dispose()

    $form = @()
    foreach ($i in 1..5) { $form += '-F', "images=@blank.jpg;type=image/jpeg" }
    $form += '-F', 'image=@blank.jpg;type=image/jpeg'
    $answer = & curl.exe -s -w '\n%{http_code}' -H 'X-API-Key: ci-smoke-key' @form http://127.0.0.1:18199/api/v1/face/verify-image
    $status = $answer[-1]
    $body = $answer[0..($answer.Length - 2)] -join "`n"
    Write-Host "verify-image: $status"
    if ($status -ne '422' -or $body -notmatch 'reference_faces_unusable' -or $body -notmatch 'no_face_detected') {
        throw "unexpected answer $status : $body"
    }
    if (-not (Invoke-RestMethod http://127.0.0.1:18199/api/v1/health).model_loaded) { throw 'the models did not load' }
    # And the way a user starts it: run-face.ps1 under the Windows PowerShell that ships with Windows.
    Stop-Process -Id $server.Id -Force
    $launcher = Start-Process -FilePath "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe" -PassThru -NoNewWindow `
        -ArgumentList '-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', '.\run-face.ps1', '-AcceptModelLicenseRisk', '-Port', '18198' `
        -RedirectStandardOutput launcher.out.log -RedirectStandardError launcher.err.log
    try {
        $health = $null
        foreach ($i in 1..60) {
            Start-Sleep -Milliseconds 500
            if ($launcher.HasExited) { throw "run-face.ps1 exited: $((Get-Content launcher.err.log -Tail 8) -join ' ')" }
            try { $health = Invoke-RestMethod http://127.0.0.1:18198/api/v1/health; break } catch { }
        }
        if (-not $health) { throw 'run-face.ps1: no answer from /api/v1/health' }
        if ((Invoke-WebRequest http://127.0.0.1:18198/demo -UseBasicParsing).StatusCode -ne 200) { throw 'run-face.ps1: no demo page' }
        if (-not (Select-String -Path launcher.out.log -Pattern 'API key\s+: [0-9a-f]{64}' -Quiet)) { throw 'run-face.ps1 printed no API key' }
    }
    finally {
        # The service is a child of that PowerShell: end the whole tree.
        & taskkill.exe /F /T /PID $launcher.Id | Out-Null
        Start-Sleep -Seconds 1
        Remove-Item launcher.out.log, launcher.err.log -ErrorAction SilentlyContinue
    }
    Write-Host 'smoke test passed'
}
catch {
    $log = (Get-Content server.out.log, server.err.log -Tail 15 -ErrorAction SilentlyContinue) -join '%0A'
    Write-Host "::error title=Windows smoke test failed::$($_.Exception.Message)%0A$log"
    exit 1
}
finally {
    if (-not $server.HasExited) { Stop-Process -Id $server.Id -Force }
    Remove-Item blank.jpg, server.out.log, server.err.log -ErrorAction SilentlyContinue
    Remove-Item models -Recurse -Force -ErrorAction SilentlyContinue
}
