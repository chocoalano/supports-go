# ESAS Support API (Go)

Layanan verifikasi wajah dan liveness, speech (STT/TTS), dan OCR. Satu binary, satu peran per
proses: `fsa --role face|speech|ocr`.

## Mencoba di Windows

1. Buka tab **Actions** di repo ini, pilih run `ci` terbaru yang job **face package (Windows)**-nya
   berhasil.
2. Unduh artefak **fsa-face-windows-x64** (perlu login GitHub; disimpan 14 hari).
3. Ekstrak, lalu ikuti `BACA-DULU.md` di dalamnya.

Saat ini hanya layanan **Face** yang dipaketkan untuk Windows.

## Paket Linux (Ubuntu 24.04 x86_64)

Artefak **fsa-linux-x64** dari job **package (Ubuntu - face, speech, OCR)** berisi ketiga layanan.
Ikuti `BACA-DULU.md` di dalamnya. Model diunduh terpisah dengan `get-models.sh`.

## Membangun dan menguji

```bash
go test ./...                                   # tanpa pustaka native
./scripts/ci/build_opencv.sh "$PWD/.opencv"     # OpenCV 4.14 (Linux dan Windows/MSYS2)
. scripts/ci/opencv_env.sh "$PWD/.opencv"
go test -tags "$FSA_GO_TAGS" ./...
```

Peran `face` dan `ocr` membutuhkan build tag `opencv`. Daftar pengaturan ada di
[.env.example](.env.example).

## Model

File model tidak disertakan di repo. Model wajah (OpenCV Zoo) belum terverifikasi ketentuan data
latihnya: layanan menolak permintaan wajah sampai operator menyatakan menerimanya lewat
`FSA_FACE_MODEL_LICENSE_ACK`.
