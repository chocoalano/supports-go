# Mencoba layanan Face di Windows 10/11 (64-bit)

Paket ini hanya untuk layanan **Face** (verifikasi wajah dan liveness). Speech dan OCR belum
tersedia untuk Windows.

1. Ekstrak seluruh isi zip ke satu folder, misalnya `C:\fsa`.
2. Buka PowerShell di folder itu.
3. Jalankan:

   ```powershell
   powershell -ExecutionPolicy Bypass -File .\run-face.ps1 -AcceptModelLicenseRisk
   ```

   Pada jalan pertama, dua file model (sekitar 39 MB) diunduh dari OpenCV Zoo dan diperiksa
   checksum-nya.
4. Buka `http://127.0.0.1:8001/demo` di browser, lalu tempel **API key** yang tercetak di
   PowerShell.
5. Berhenti dengan `Ctrl+C`.

`-AcceptModelLicenseRisk` berarti Anda menyetujui pemakaian model yang ketentuan data latihnya
belum terverifikasi. Itu bukan lisensi; keputusan untuk produksi adalah keputusan legal.

Layanan hanya mendengarkan di `127.0.0.1`, jadi tidak bisa diakses dari komputer lain. Jangan
membukanya ke jaringan tanpa reverse proxy TLS dan pengaturan produksi.

Windows SmartScreen bisa memperingatkan karena `fsa.exe` tidak ditandatangani.
