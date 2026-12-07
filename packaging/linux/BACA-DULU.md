# Paket Linux: Face, Speech, dan OCR

Untuk **Ubuntu 24.04 x86_64**. Python tidak dibutuhkan.

```bash
sudo mkdir -p /opt/fsa
sudo tar -xzf fsa-linux-x64.tar.gz -C /opt/fsa --strip-components=1
cd /opt/fsa
sha256sum -c SHA256SUMS --quiet   # pastikan paket utuh
sudo ./install-deps.sh            # paket Ubuntu: tesseract, pustaka video, lame
sudo ./get-models.sh              # model sekitar 700 MB, checksum diperiksa
```

Coba satu layanan (hanya bisa diakses dari mesin itu sendiri):

```bash
./run-local.sh speech                              # port 8002
./run-local.sh ocr                                 # port 8003
./run-local.sh face --accept-model-license-risk    # port 8001
```

API key tercetak saat layanan dimulai. Cek kesiapan:

```bash
curl http://127.0.0.1:8002/api/v1/speech/ready
curl http://127.0.0.1:8003/api/v1/ocr/ready
curl http://127.0.0.1:8001/api/v1/health
```

## Sebelum dipakai di produksi

* `run-local.sh` hanya untuk mencoba. Produksi memerlukan service systemd, reverse proxy TLS, API
  key tetap, dan batas beban yang sesuai kapasitas server.
* Kapasitas server kecil (misalnya 2 vCPU / 2 GB) harus diuji dulu di server dengan spesifikasi
  yang sama.
* Model wajah: ketentuan data latihnya belum terverifikasi. Model suara: lisensi OpenRAIL-M.
  Keduanya perlu keputusan legal. Lisensi pustaka ada di folder `licenses/`.
