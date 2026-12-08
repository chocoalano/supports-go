# Use the package the way its notes say, on a PATH that holds nothing but Windows so that a missing
# DLL shows: the three services are started with run.ps1 under the Windows PowerShell that ships
# with Windows, and each is used for real. A spoken sentence is transcribed back, a document is
# read, a picture without a face is refused.
#
#   smoke_windows.ps1 -Package <folder> [-ModelCache <folder>]
#
# The package folder is copied; nothing is written into it.
param([Parameter(Mandatory)][string]$Package, [string]$ModelCache = '')
$ErrorActionPreference = 'Stop'

$env:PATH = "$env:SystemRoot\System32;$env:SystemRoot"
$work = Join-Path ([IO.Path]::GetTempPath()) ('fsa smoke ' + [IO.Path]::GetRandomFileName())  # with spaces, on purpose
$app = Join-Path $work 'app'
New-Item -ItemType Directory $app | Out-Null
Copy-Item -Recurse (Join-Path (Resolve-Path $Package) '*') $app
if ($ModelCache -and (Test-Path $ModelCache)) { Copy-Item -Recurse $ModelCache (Join-Path $app 'models') }

$services = @{}

function Start-Role([string]$role, [int]$port, [string[]]$flags = @()) {
    $arguments = @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-File', 'run.ps1', $role, '-Port', "$port") + $flags
    $process = Start-Process -FilePath "$env:SystemRoot\System32\WindowsPowerShell\v1.0\powershell.exe" -PassThru -NoNewWindow `
        -WorkingDirectory $app -ArgumentList $arguments `
        -RedirectStandardOutput (Join-Path $work "$role.out.log") -RedirectStandardError (Join-Path $work "$role.err.log")
    $services[$role] = @{ Process = $process; Port = $port }
}

function Wait-Ready([string]$role, [string]$path) {
    $url = "http://127.0.0.1:$($services[$role].Port)$path"
    # Long: the first start downloads the role's models.
    foreach ($i in 1..1200) {
        Start-Sleep -Milliseconds 500
        if ($services[$role].Process.HasExited) { throw "$role exited before it was ready" }
        try { $null = Invoke-RestMethod $url; break } catch { if ($i -eq 1200) { throw "$role is not ready: $url $_" } }
    }
    $log = Get-Content -Raw (Join-Path $work "$role.out.log")
    if ($log -notmatch 'API key\s+: ([0-9a-f]{64})') { throw "$role printed no API key" }
    $services[$role].Key = $Matches[1]
}

# The answer's body is left in $work\answer; anything but the expected status is an error.
function Call([string]$role, [string]$path, [string]$want, [string[]]$arguments) {
    $answer = Join-Path $work 'answer'
    $url = "http://127.0.0.1:$($services[$role].Port)$path"
    $got = & curl.exe -s -m 300 -o $answer -w '%{http_code}' -H "X-API-Key: $($services[$role].Key)" @arguments $url
    if ($got -ne $want) {
        $body = if (Test-Path $answer) { Get-Content -Raw $answer } else { '' }
        throw "$url answered $got, expected $want : $body"
    }
    return $answer
}

function New-Pdf([string]$path) {
    $content = 'BT /F1 36 Tf 40 120 Td (INVOICE 48213) Tj 0 -60 Td (TOTAL 975000) Tj ET'
    $objects = @(
        '<< /Type /Catalog /Pages 2 0 R >>'
        '<< /Type /Pages /Kids [3 0 R] /Count 1 >>'
        '<< /Type /Page /Parent 2 0 R /MediaBox [0 0 400 200] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>'
        "<< /Length $($content.Length) >>`nstream`n$content`nendstream"
        '<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>'
    )
    $text = "%PDF-1.7`n"
    $offsets = @()
    for ($i = 0; $i -lt $objects.Count; $i++) {
        $offsets += $text.Length
        $text += "$($i + 1) 0 obj`n$($objects[$i])`nendobj`n"
    }
    $xref = $text.Length
    $text += "xref`n0 6`n0000000000 65535 f `n"
    foreach ($offset in $offsets) { $text += ('{0:D10} 00000 n ' -f $offset) + "`n" }
    $text += "trailer`n<< /Size 6 /Root 1 0 R >>`nstartxref`n$xref`n%%EOF`n"
    [IO.File]::WriteAllText($path, $text, [Text.Encoding]::ASCII)
}

# The PDF worker asked directly: does its memory limit hold? A page rendered at 1200 dpi needs
# about 90 MB. Returns what the worker wrote.
function Invoke-PdfWorker([string]$pdf, [int]$memoryMB) {
    $requests = Join-Path $work 'requests.jsonl'
    $out = Join-Path $work 'worker.out'
    $lines = '{"op":"open","path":"' + $pdf.Replace('\', '/') + '"}' + "`n" +
        '{"op":"render","index":0,"dpi":1200,"white_out":[],"max_pixels":100000000}' + "`n" + '{"op":"close"}' + "`n"
    [IO.File]::WriteAllText($requests, $lines, (New-Object Text.UTF8Encoding $false))
    $worker = Join-Path $app 'native\pdfium\fsa-pdfium-worker.exe'
    # Redirected to files by Windows itself: the picture's bytes pass through no PowerShell pipeline.
    $process = Start-Process -FilePath $worker -ArgumentList '--cpu-seconds', '60', '--memory-mb', "$memoryMB" `
        -NoNewWindow -Wait -PassThru -RedirectStandardInput $requests -RedirectStandardOutput $out
    if ($process.ExitCode -ne 0) { throw "the PDF worker exited with $($process.ExitCode) at $memoryMB MB" }
    $bytes = [IO.File]::ReadAllBytes($out)
    return @{ Size = $bytes.Length; Head = [Text.Encoding]::ASCII.GetString($bytes, 0, [Math]::Min($bytes.Length, 400)) }
}

# Each part is tried whatever the others did, so that one run tells all that is wrong.
$failed = @()
function Test-Part([string]$name, [scriptblock]$test) {
    try { & $test; Write-Host "${name}: ok" }
    catch { $script:failed += "${name}: $($_.Exception.Message)" }
}

try {
    Set-Location $work  # curl reads files by name, relative to here
    New-Pdf (Join-Path $work 'invoice.pdf')
    Test-Part 'face' {
        # Face: the models must load, look at a plain grey picture, and find nobody.
        Start-Role face 18101 @('-AcceptModelLicenseRisk')
        Wait-Ready face '/api/v1/health'
        Add-Type -AssemblyName System.Drawing
        $bitmap = New-Object System.Drawing.Bitmap 640, 480
        $graphics = [System.Drawing.Graphics]::FromImage($bitmap)
        $graphics.Clear([System.Drawing.Color]::Gray)
        $blank = Join-Path $work 'blank.jpg'
        $bitmap.Save($blank, [System.Drawing.Imaging.ImageFormat]::Jpeg)
        $graphics.Dispose(); $bitmap.Dispose()
        $form = @()
        foreach ($i in 1..5) { $form += '-F', 'images=@blank.jpg;type=image/jpeg' }
        $form += '-F', 'image=@blank.jpg;type=image/jpeg'
        $answer = Call face '/api/v1/face/verify-image' '422' $form
        if ((Get-Content -Raw $answer) -notmatch 'no_face_detected') { throw "face: $(Get-Content -Raw $answer)" }
        if ((Invoke-WebRequest "http://127.0.0.1:18101/demo" -UseBasicParsing).StatusCode -ne 200) { throw 'no demo page' }
    }
    Test-Part 'speech' {
        # Speech: say a sentence, then transcribe what was said.
        Start-Role speech 18102
        Wait-Ready speech '/api/v1/speech/ready'
        [IO.File]::WriteAllText((Join-Path $work 'say.json'), '{"text":"Selamat pagi. Hari ini kita mulai rapat pukul sembilan.","voice":"id_female"}')
        $answer = Call speech '/api/v1/speech/synthesize' '200' @('-H', 'Content-Type: application/json', '--data-binary', '@say.json')
        Copy-Item $answer (Join-Path $work 'hello.mp3')
        $size = (Get-Item (Join-Path $work 'hello.mp3')).Length
        if ($size -le 10000) { throw "synthesis is only $size bytes" }
        $started = Get-Date
        $answer = Call speech '/api/v1/speech/transcribe' '200' @('-F', 'audio=@hello.mp3;type=audio/mpeg', '-F', 'language=id')
        $seconds = [int]((Get-Date) - $started).TotalSeconds
        $transcript = Get-Content -Raw $answer
        if ($transcript -notmatch 'selamat pagi' -or $transcript -notmatch 'rapat') { throw "transcript: $transcript" }
        Write-Host "speech: ($size bytes spoken, transcribed in ${seconds}s): $transcript"
    }
    Test-Part 'OCR' {
        # OCR: one page with text, taken from the PDF itself and then read from its picture.
        Start-Role ocr 18103
        Wait-Ready ocr '/api/v1/ocr/ready'
        foreach ($mode in 'native', 'ocr') {
            $answer = Call ocr '/api/v1/ocr/extract' '200' @('-F', 'file=@invoice.pdf;type=application/pdf', '-F', "mode=$mode", '-F', 'languages=eng')
            $read = Get-Content -Raw $answer
            if ($read -notmatch 'INVOICE 48213' -or $read -notmatch '975000') { throw "ocr $mode : $read" }
        }
    }
    Test-Part 'PDF worker memory limit' {
        $enough = Invoke-PdfWorker (Join-Path $work 'invoice.pdf') 2048
        if ($enough.Size -lt 20000000) { throw "the PDF worker did not render with 2048 MB: $($enough.Head)" }
        $tight = Invoke-PdfWorker (Join-Path $work 'invoice.pdf') 48
        if ($tight.Size -gt 100000 -or $tight.Head -notmatch '"ok":false') {
            throw "the PDF worker's memory limit does not hold: $($tight.Size) bytes, $($tight.Head)"
        }
    }
    if ($failed) { throw ($failed -join "`n") }

    if ($ModelCache -and -not (Test-Path $ModelCache)) { Copy-Item -Recurse (Join-Path $app 'models') $ModelCache }
    Write-Host '::notice title=Windows package smoke::passed: face, speech and OCR answered from the packaged files'
}
catch {
    $log = foreach ($file in Get-ChildItem $work -Filter '*.log') { "--- $($file.Name)"; Get-Content $file.FullName -Tail 8 }
    $text = "$($_.Exception.Message)`n$($log -join "`n")".Replace('%', '%25').Replace("`r", '').Replace("`n", '%0A')
    Write-Host "::error title=Windows smoke test failed::$text"
    exit 1
}
finally {
    # Each service is a child of its PowerShell: end the whole tree.
    foreach ($service in $services.Values) { & taskkill.exe /F /T /PID $service.Process.Id 2>&1 | Out-Null }
}
# Not whatever taskkill left behind: reaching this line means every check passed.
exit 0
