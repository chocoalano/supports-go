# Paket Windows: Face, Speech, dan OCR

Untuk **Windows 10 (1903 atau lebih baru) / Windows 11, 64-bit**. Python tidak dibutuhkan.

1. Ekstrak seluruh isi zip ke satu folder, misalnya `C:\fsa`.
2. Khusus **Speech**: pasang *Microsoft Visual C++ Redistributable (x64)* jika belum ada. Gratis
   dari Microsoft: <https://aka.ms/vs/17/release/vc_redist.x64.exe>
3. Buka PowerShell di folder itu, lalu jalankan satu layanan (satu jendela PowerShell per layanan):

   ```powershell
   powershell -ExecutionPolicy Bypass -File .\run.ps1 speech                          # port 8002
   powershell -ExecutionPolicy Bypass -File .\run.ps1 ocr                             # port 8003
   powershell -ExecutionPolicy Bypass -File .\run.ps1 face -AcceptModelLicenseRisk    # port 8001
   ```

   Pada jalan pertama, model layanan itu diunduh dan diperiksa checksum-nya (Face sekitar 39 MB,
   Speech sekitar 650 MB).
4. Buka `http://127.0.0.1:<port>/demo` di browser, lalu tempel **API key** yang tercetak di
   PowerShell.
5. Berhenti dengan `Ctrl+C`.

`-AcceptModelLicenseRisk` berarti Anda menyetujui pemakaian model wajah yang ketentuan data
latihnya belum terverifikasi. Itu bukan lisensi; keputusan untuk produksi adalah keputusan legal.

## Sebelum dipakai di produksi

* `run.ps1` hanya untuk mencoba. Layanan hanya mendengarkan di `127.0.0.1`. Jangan membukanya ke
  jaringan tanpa reverse proxy TLS, API key tetap, dan batas beban yang sesuai kapasitas server.
* Paket Windows tidak dibandingkan angka demi angka dengan layanan Python, tidak seperti paket
  Linux. Uji dulu dengan data Anda sendiri.
* Model suara berlisensi OpenRAIL-M (ada batasan pemakaian). Lisensi pustaka ada di folder
  `licenses/`.
* Windows SmartScreen bisa memperingatkan karena program tidak ditandatangani.
