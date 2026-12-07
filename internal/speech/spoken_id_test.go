package speech

import "testing"

// The offline model misreads grouped amounts such as "Rp5.250.000", and reads the
// same sentence correctly when the numbers are written as words.
func TestSpokenIndonesian(t *testing.T) {
	for in, want := range map[string]string{
		"Selamat pagi, Pak Budi.":    "Selamat pagi, Pak Budi.",
		"Gaji Rp5.250.000 sudah":     "Gaji lima juta dua ratus lima puluh ribu rupiah sudah",
		"Rp. 1.000,00":               "seribu rupiah",
		"IDR 2.000.":                 "dua ribu rupiah.",
		"Rp 1.500,50":                "seribu lima ratus koma lima nol rupiah",
		"2.500.000.000":              "dua miliar lima ratus juta",
		"1.000.000.000.000":          "satu triliun",
		"pukul 08.30":                "pukul delapan tiga puluh",
		"jam 17.00 WIB":              "jam tujuh belas WIB",
		"mulai 08:05.":               "mulai delapan nol lima.",
		"tanggal 07/12/2026":         "tanggal tujuh Desember dua ribu dua puluh enam",
		"2026-01-31":                 "tiga puluh satu Januari dua ribu dua puluh enam",
		"31/13/2026":                 "tiga puluh satu/tiga belas/dua ribu dua puluh enam",
		"cuti 3,5 hari":              "cuti tiga koma lima hari",
		"naik 75%":                   "naik tujuh puluh lima persen",
		"1.250 karyawan":             "seribu dua ratus lima puluh karyawan",
		"tahun 2026.":                "tahun dua ribu dua puluh enam.",
		"lantai 2, ruang 11":         "lantai dua, ruang sebelas",
		"ke-3 kalinya":               "ketiga kalinya",
		"hubungi 081234567890":       "hubungi nol delapan satu dua tiga empat lima enam tujuh delapan sembilan nol",
		"NIK 3201234567890001":       "NIK tiga dua nol satu dua tiga empat lima enam tujuh delapan sembilan nol nol nol satu",
		"kode 007":                   "kode nol nol tujuh",
		"nilai 0":                    "nilai nol",
		"100 119 200 1100 21000 115": "seratus seratus sembilan belas dua ratus seribu seratus dua puluh satu ribu seratus lima belas",
	} {
		if got := spokenIndonesian(in); got != want {
			t.Errorf("spokenIndonesian(%q)\n got  %q\n want %q", in, got, want)
		}
	}
}
