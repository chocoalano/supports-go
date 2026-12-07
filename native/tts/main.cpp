// fsa-tts-helper: isolated offline native Text-to-Speech worker for the ESAS Support API (Go).
//
// Uses sherpa-onnx v2.x C API (Apache-2.0, GPL-free) with Supertonic 3 (voices named
// supertonic-<f|m><1..5>-<lang>, model under OpenRAIL-M) or Piper VITS ONNX models.
// Zero Python, zero espeak-ng, zero piper-phonemize.
//
// Protocol (stdin/stdout, one synthesis request per isolated process):
//   stdin : one JSON line: {"text":"...","voice":"id_ID-news_tts-medium","speed":1.0}
//   stdout: 16-bit PCM mono WAV bytes (RIFF/WAVE) on exit 0.
//   stderr: sanitized JSON error {"code":"...","message":"..."} on non-zero exit (never logs input text).

#include <nlohmann/json.hpp>
#include <sherpa-onnx/c-api/c-api.h>

#include <algorithm>
#include <cctype>
#include <cmath>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <filesystem>
#include <fstream>
#include <iostream>
#include <sstream>
#include <string>
#include <unordered_map>
#include <unordered_set>
#include <vector>

namespace fs = std::filesystem;
using json = nlohmann::json;

namespace {

void fail_json(const std::string& code, const std::string& message, int exit_code = 1) {
  json err = {{"ok", false}, {"code", code}, {"message", message}};
  std::string line = err.dump();
  line.push_back('\n');
  std::fwrite(line.data(), 1, line.size(), stderr);
  std::fflush(stderr);
  std::exit(exit_code);
}

bool valid_voice_name(const std::string& v) {
  if (v.empty() || v.size() > 128) return false;
  if (v.find("..") != std::string::npos) return false;
  for (unsigned char c : v) {
    if (c == '/' || c == '\\' || c < 0x20 || c == 0x7f) return false;
  }
  return true;
}

bool starts_with(const std::string& s, const std::string& prefix) {
  return s.size() >= prefix.size() && s.compare(0, prefix.size(), prefix) == 0;
}

std::string to_lower_ascii(const std::string& s) {
  std::string out;
  out.reserve(s.size());
  for (unsigned char c : s) {
    out.push_back(static_cast<char>(std::tolower(c)));
  }
  return out;
}

// Decode UTF-8 string into Unicode codepoints (lossy for invalid sequences).
std::vector<int32_t> utf8_to_codepoints(const std::string& s) {
  std::vector<int32_t> out;
  size_t i = 0;
  const size_t n = s.size();
  while (i < n) {
    unsigned char c = static_cast<unsigned char>(s[i]);
    if (c < 0x80) {
      out.push_back(static_cast<int32_t>(c));
      ++i;
    } else if ((c & 0xE0) == 0xC0 && i + 1 < n) {
      int32_t cp = ((c & 0x1F) << 6) | (static_cast<unsigned char>(s[i + 1]) & 0x3F);
      out.push_back(cp);
      i += 2;
    } else if ((c & 0xF0) == 0xE0 && i + 2 < n) {
      int32_t cp = ((c & 0x0F) << 12) |
                   ((static_cast<unsigned char>(s[i + 1]) & 0x3F) << 6) |
                   (static_cast<unsigned char>(s[i + 2]) & 0x3F);
      out.push_back(cp);
      i += 3;
    } else if ((c & 0xF8) == 0xF0 && i + 3 < n) {
      int32_t cp = ((c & 0x07) << 18) |
                   ((static_cast<unsigned char>(s[i + 1]) & 0x3F) << 12) |
                   ((static_cast<unsigned char>(s[i + 2]) & 0x3F) << 6) |
                   (static_cast<unsigned char>(s[i + 3]) & 0x3F);
      out.push_back(cp);
      i += 4;
    } else {
      ++i;
    }
  }
  return out;
}

// Load allowed single-codepoint tokens from Piper's tokens.txt.
std::unordered_set<int32_t> load_allowed_tokens(const fs::path& tokens_path) {
  std::unordered_set<int32_t> allowed;
  std::ifstream in(tokens_path);
  std::string line;
  while (std::getline(in, line)) {
    if (line.empty()) continue;
    // Format: "<symbol> <id>" (note: space symbol itself is "  3").
    size_t sep = line.rfind(' ');
    if (sep == std::string::npos || sep == 0) continue;
    std::string sym = line.substr(0, sep);
    auto cps = utf8_to_codepoints(sym);
    if (cps.size() == 1) {
      allowed.insert(cps[0]);
    }
  }
  return allowed;
}

// ------------------------------------------------------------ Number verbalizers

std::string number_to_indonesian(int64_t n) {
  static const char* kSmall[] = {
      "nol", "satu", "dua", "tiga", "empat", "lima",
      "enam", "tujuh", "delapan", "sembilan", "sepuluh", "sebelas"};
  if (n < 0) return "minus " + number_to_indonesian(-n);
  if (n < 12) return kSmall[n];
  if (n < 20) return std::string(kSmall[n - 10]) + " belas";
  if (n < 100) {
    std::string s = std::string(kSmall[n / 10]) + " puluh";
    if (n % 10 != 0) s += " " + number_to_indonesian(n % 10);
    return s;
  }
  if (n < 200) {
    std::string s = "seratus";
    if (n % 100 != 0) s += " " + number_to_indonesian(n % 100);
    return s;
  }
  if (n < 1000) {
    std::string s = std::string(kSmall[n / 100]) + " ratus";
    if (n % 100 != 0) s += " " + number_to_indonesian(n % 100);
    return s;
  }
  if (n < 2000) {
    std::string s = "seribu";
    if (n % 1000 != 0) s += " " + number_to_indonesian(n % 1000);
    return s;
  }
  if (n < 1000000) {
    std::string s = number_to_indonesian(n / 1000) + " ribu";
    if (n % 1000 != 0) s += " " + number_to_indonesian(n % 1000);
    return s;
  }
  if (n < 1000000000) {
    std::string s = number_to_indonesian(n / 1000000) + " juta";
    if (n % 1000000 != 0) s += " " + number_to_indonesian(n % 1000000);
    return s;
  }
  std::string out;
  std::string digits = std::to_string(n);
  for (size_t i = 0; i < digits.size(); ++i) {
    if (i > 0) out += ' ';
    out += kSmall[digits[i] - '0'];
  }
  return out;
}

std::string number_to_english(int64_t n) {
  static const char* kOnes[] = {
      "zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine",
      "ten", "eleven", "twelve", "thirteen", "fourteen", "fifteen", "sixteen",
      "seventeen", "eighteen", "nineteen"};
  static const char* kTens[] = {
      "", "", "twenty", "thirty", "forty", "fifty", "sixty", "seventy", "eighty", "ninety"};
  if (n < 0) return "minus " + number_to_english(-n);
  if (n < 20) return kOnes[n];
  if (n < 100) {
    std::string s = kTens[n / 10];
    if (n % 10 != 0) s += " " + std::string(kOnes[n % 10]);
    return s;
  }
  if (n < 1000) {
    std::string s = std::string(kOnes[n / 100]) + " hundred";
    if (n % 100 != 0) s += " " + number_to_english(n % 100);
    return s;
  }
  if (n < 1000000) {
    std::string s = number_to_english(n / 1000) + " thousand";
    if (n % 1000 != 0) s += " " + number_to_english(n % 1000);
    return s;
  }
  if (n < 1000000000) {
    std::string s = number_to_english(n / 1000000) + " million";
    if (n % 1000000 != 0) s += " " + number_to_english(n % 1000000);
    return s;
  }
  std::string out;
  std::string digits = std::to_string(n);
  for (size_t i = 0; i < digits.size(); ++i) {
    if (i > 0) out += ' ';
    out += kOnes[digits[i] - '0'];
  }
  return out;
}

std::string normalize_text_numbers(const std::string& text, bool indonesian) {
  std::string out;
  out.reserve(text.size() + 32);
  const size_t n = text.size();
  size_t i = 0;
  while (i < n) {
    unsigned char c = static_cast<unsigned char>(text[i]);
    if (std::isdigit(c)) {
      size_t j = i;
      while (j < n && std::isdigit(static_cast<unsigned char>(text[j]))) ++j;
      std::string num_str = text.substr(i, j - i);
      if (!out.empty() && out.back() != ' ') out.push_back(' ');
      if (num_str.size() <= 9) {
        int64_t val = std::stoll(num_str);
        out += indonesian ? number_to_indonesian(val) : number_to_english(val);
      } else {
        for (size_t k = 0; k < num_str.size(); ++k) {
          if (k > 0) out.push_back(' ');
          int d = num_str[k] - '0';
          out += indonesian ? number_to_indonesian(d) : number_to_english(d);
        }
      }
      if (j < n && std::isalpha(static_cast<unsigned char>(text[j]))) out.push_back(' ');
      i = j;
    } else if (c == '%') {
      out += indonesian ? " persen " : " percent ";
      ++i;
    } else if (c == '&') {
      out += indonesian ? " dan " : " and ";
      ++i;
    } else if (c == '$' && !indonesian) {
      out += " dollars ";
      ++i;
    } else if (c == '\r' || c == '\t') {
      out.push_back(' ');
      ++i;
    } else {
      out.push_back(static_cast<char>(c));
      ++i;
    }
  }
  return out;
}

// ------------------------------------------- Clean-room Indonesian G2P (IPA)

bool is_vowel_char(char c) {
  return c == 'a' || c == 'e' || c == 'i' || c == 'o' || c == 'u';
}

// Common Indonesian words/prefixes where orthographic 'e' is pronounced as schwa /ə/.
bool indonesian_e_is_schwa(const std::string& word, size_t pos) {
  static const std::unordered_set<std::string> kFrontE = {
      "tes", "teks", "teknis", "teknologi", "telepon", "televisi", "tempe", "tenda",
      "meja", "merah", "mereka", "mesin", "meter", "metode", "medan", "media", "menu",
      "bebek", "beda", "bebas", "bensin", "besok", "beta", "bekerja",
      "kertas", "kereta", "kelas", "keluar", "kepala", "kemarin", "kembali",
      "desa", "dewan", "demo", "detail", "data", "dekat", "dengan",
      "lewat", "lebar", "leher", "lensa", "level",
      "peta", "pesta", "peserta", "pena", "pekan", "perak", "pesan",
      "sehat", "sepeda", "sepatu", "senin", "selasa", "selesai", "semua", "selamat",
      "verifikasi", "versi", "video", "sistem", "proses", "proyek", "dokumen", "efek",
      "ekonomi", "energi", "es", "etika", "event", "area", "arena", "agen", "aset",
      "indonesia", "independen", "internet", "internasional", "kamera", "kafe", "kode",
      "komputer", "konten", "konsep", "kredit", "kue", "modern", "model", "momen",
      "nomor", "objek", "oke", "operasi", "paket", "panel", "pasien", "periode",
      "persen", "poin", "potensi", "presiden", "profil", "prosedur", "rekening",
      "rencana", "resmi", "respon", "revisi", "sore", "spesial", "stasiun", "sukses",
      "sumber", "target", "tema", "tempat", "tenaga", "tengah", "tentang", "terima",
      "tersebut", "tetapi", "tiket", "tipe", "toleransi", "tren", "ujian", "unit",
      "update", "user", "utama", "wajah", "waktu", "warga", "web", "wilayah"};

  // Explicit schwa words where first 'e' is clearly /ə/.
  static const std::unordered_set<std::string> kSchwaFirstE = {
      "selamat", "dengan", "terima", "sekarang", "semua", "seperti", "sedang", "belum",
      "besar", "benar", "berapa", "bersama", "berhasil", "bekerja", "belajar", "berjalan",
      "kecil", "ketika", "kembali", "kemarin", "kepada", "kerja", "keluar", "kelas",
      "kepala", "keamanan", "kebutuhan", "kecepatan", "kegiatan", "kejadian", "keluarga",
      "lebih", "lembaga", "lengkap", "menggunakan", "menjadi", "memiliki", "membuat",
      "memberikan", "membantu", "melakukan", "melihat", "mendapatkan", "mengetahui",
      "negeri", "negara", "pekerjaan", "pelayanan", "pemerintah", "pengguna", "penting",
      "perlu", "pertama", "perusahaan", "pesan", "peserta", "petugas", "sebagai", "sebuah",
      "secara", "segera", "sehingga", "sekitar", "selalu", "selama", "selesai", "seluruh",
      "sementara", "semoga", "sendiri", "sepatu", "sepeda", "sepuluh", "seratus", "seribu",
      "sesuai", "setelah", "setiap", "teman", "tempat", "tengah", "tentang", "terbaik",
      "terdapat", "terjadi", "terkait", "terlalu", "termasuk", "tersebut", "tersedia",
      "terutama", "tetapi", "dekat", "delapan", "depan", "sebelas", "sembilan", "enam",
      "empat", "rencana", "resmi", "sumber"};

  // First 'e' in known schwa words -> /ə/
  if (kSchwaFirstE.count(word)) {
    size_t first_e = word.find('e');
    if (pos == first_e) return true;
  }
  // Open-syllable Indonesian prefixes: me-, pe-, be-, te-, se-, ke- (when word len >= 4)
  if (pos == 1 && word.size() >= 4) {
    char p0 = word[0];
    if ((p0 == 'm' || p0 == 'p' || p0 == 'b' || p0 == 't' || p0 == 's' || p0 == 'k') &&
        !kFrontE.count(word)) {
      return true;
    }
  }
  // Common prefix ber-, ter-, per-, mem-, men-, meng-, meny-, pem-, pen-, peng-
  if (pos == 1 && word.size() >= 5) {
    if (starts_with(word, "ber") || starts_with(word, "ter") || starts_with(word, "per") ||
        starts_with(word, "mem") || starts_with(word, "men") || starts_with(word, "pem") ||
        starts_with(word, "pen")) {
      return true;
    }
  }
  return false;
}

// Convert one lowercase ASCII Indonesian word into IPA codepoints with penultimate stress.
std::vector<int32_t> indonesian_word_to_ipa(const std::string& word) {
  // Represent syllables/segments so we can place primary stress ˈ (U+02C8) on the right syllable.
  struct Phoneme {
    int32_t cp;
    bool is_vowel;
    bool is_schwa;
  };
  std::vector<Phoneme> phs;
  phs.reserve(word.size() * 2);

  const size_t n = word.size();
  size_t i = 0;
  while (i < n) {
    char c = word[i];
    char next = (i + 1 < n) ? word[i + 1] : '\0';

    // Digraphs
    if (c == 'n' && next == 'g') {
      phs.push_back({0x014B, false, false});  // ŋ
      i += 2;
      continue;
    }
    if (c == 'n' && next == 'y') {
      phs.push_back({0x0272, false, false});  // ɲ
      i += 2;
      continue;
    }
    if (c == 's' && next == 'y') {
      phs.push_back({0x0283, false, false});  // ʃ
      i += 2;
      continue;
    }
    if (c == 'k' && next == 'h') {
      phs.push_back({'x', false, false});
      i += 2;
      continue;
    }
    // Diphthongs at word end or before consonant
    if (c == 'a' && next == 'i' && (i + 2 == n)) {
      phs.push_back({'a', true, false});
      phs.push_back({'j', false, false});
      i += 2;
      continue;
    }
    if (c == 'a' && next == 'u' && (i + 2 == n)) {
      phs.push_back({'a', true, false});
      phs.push_back({'w', false, false});
      i += 2;
      continue;
    }
    if (c == 'o' && next == 'i' && (i + 2 == n)) {
      phs.push_back({'o', true, false});
      phs.push_back({'j', false, false});
      i += 2;
      continue;
    }

    switch (c) {
      case 'a':
        phs.push_back({'a', true, false});
        break;
      case 'e':
        if (indonesian_e_is_schwa(word, i)) {
          phs.push_back({0x0259, true, true});  // ə
        } else {
          phs.push_back({'e', true, false});
        }
        break;
      case 'i':
        phs.push_back({'i', true, false});
        break;
      case 'o':
        phs.push_back({'o', true, false});
        break;
      case 'u':
        phs.push_back({'u', true, false});
        break;
      case 'c':
        phs.push_back({'t', false, false});
        phs.push_back({0x0283, false, false});  // tʃ
        break;
      case 'j':
        phs.push_back({'d', false, false});
        phs.push_back({0x0292, false, false});  // dʒ
        break;
      case 'g':
        phs.push_back({0x0261, false, false});  // ɡ
        break;
      case 'y':
        phs.push_back({'j', false, false});
        break;
      case 'v':
        phs.push_back({'f', false, false});
        break;
      case 'q':
        phs.push_back({'k', false, false});
        break;
      case 'x':
        phs.push_back({'k', false, false});
        phs.push_back({'s', false, false});
        break;
      case 'k':
        if (i + 1 == n && i > 0 && is_vowel_char(word[i - 1])) {
          phs.push_back({0x0294, false, false});  // ʔ (glottal stop in final -k)
        } else {
          phs.push_back({'k', false, false});
        }
        break;
      case 'b': case 'd': case 'f': case 'h': case 'l':
      case 'm': case 'n': case 'p': case 'r': case 's':
      case 't': case 'w': case 'z':
        phs.push_back({static_cast<int32_t>(c), false, false});
        break;
      default:
        break;
    }
    ++i;
  }

  // Locate vowel nuclei to place primary stress ˈ (U+02C8) on penultimate syllable
  // (or final syllable if penultimate is schwa /ə/).
  std::vector<size_t> vowel_pos;
  for (size_t idx = 0; idx < phs.size(); ++idx) {
    if (phs[idx].is_vowel) vowel_pos.push_back(idx);
  }
  size_t stress_insert = std::string::npos;
  if (vowel_pos.size() >= 2) {
    size_t target_v = vowel_pos[vowel_pos.size() - 2];
    if (phs[target_v].is_schwa) {
      target_v = vowel_pos.back();
    }
    // Place stress before the onset consonant of the target syllable if any.
    size_t onset = target_v;
    if (onset > 0 && !phs[onset - 1].is_vowel) {
      onset -= 1;
      // Keep affricate tʃ / dʒ together.
      if (onset > 0 && (phs[onset].cp == 0x0283 || phs[onset].cp == 0x0292) &&
          (phs[onset - 1].cp == 't' || phs[onset - 1].cp == 'd')) {
        onset -= 1;
      }
    }
    stress_insert = onset;
  } else if (vowel_pos.size() == 1 && phs.size() >= 2) {
    stress_insert = 0;
  }

  std::vector<int32_t> out;
  out.reserve(phs.size() + 1);
  for (size_t idx = 0; idx < phs.size(); ++idx) {
    if (idx == stress_insert) {
      out.push_back(0x02C8);  // ˈ
    }
    out.push_back(phs[idx].cp);
  }
  return out;
}

// Split Indonesian text into sentences and convert each into Piper IPA codepoints.
std::vector<std::vector<int32_t>> phonemize_indonesian(
    const std::string& raw_text, const std::unordered_set<int32_t>& allowed) {
  std::string text = normalize_text_numbers(raw_text, true);
  std::vector<std::vector<int32_t>> sentences;
  std::vector<int32_t> cur;

  auto flush_sentence = [&]() {
    // Trim leading/trailing spaces.
    while (!cur.empty() && cur.front() == ' ') cur.erase(cur.begin());
    while (!cur.empty() && cur.back() == ' ') cur.pop_back();
    if (!cur.empty()) {
      sentences.push_back(std::move(cur));
      cur.clear();
    }
  };

  auto push_cp = [&](int32_t cp) {
    if (!allowed.empty() && !allowed.count(cp)) return;
    if (cp == ' ' && (cur.empty() || cur.back() == ' ')) return;
    cur.push_back(cp);
  };

  const size_t n = text.size();
  size_t i = 0;
  while (i < n) {
    unsigned char c = static_cast<unsigned char>(text[i]);
    if (std::isalpha(c)) {
      size_t j = i;
      while (j < n && std::isalpha(static_cast<unsigned char>(text[j]))) ++j;
      std::string word = to_lower_ascii(text.substr(i, j - i));
      auto ipa = indonesian_word_to_ipa(word);
      if (!cur.empty() && cur.back() != ' ' && cur.back() != '(' && cur.back() != '"') {
        push_cp(' ');
      }
      for (int32_t cp : ipa) push_cp(cp);
      i = j;
    } else if (c == '.' || c == '!' || c == '?' || c == '\n' || c == ';') {
      if (c == '.' || c == '!' || c == '?' || c == ';') {
        push_cp(static_cast<int32_t>(c));
      }
      flush_sentence();
      ++i;
    } else if (c == ',' || c == ':') {
      push_cp(static_cast<int32_t>(c));
      push_cp(' ');
      ++i;
    } else if (c == '-' || std::isspace(c)) {
      push_cp(' ');
      ++i;
    } else {
      ++i;
    }
  }
  flush_sentence();
  return sentences;
}

// ------------------------------------------- English lexicon + OOV fallback

using LexiconMap = std::unordered_map<std::string, std::vector<int32_t>>;

LexiconMap load_english_lexicon(const fs::path& lexicon_path) {
  LexiconMap lex;
  lex.reserve(180000);
  std::ifstream in(lexicon_path);
  std::string line;
  while (std::getline(in, line)) {
    if (line.empty() || line[0] == '#') continue;
    size_t bar = line.find(" || ");
    if (bar == std::string::npos || bar == 0) continue;
    std::string key = to_lower_ascii(line.substr(0, bar));
    // Single-word entries only for fast O(1) word lookup.
    if (key.find(' ') != std::string::npos) continue;
    std::string rhs = line.substr(bar + 4);
    std::vector<int32_t> cps;
    cps.reserve(rhs.size());
    auto all = utf8_to_codepoints(rhs);
    for (int32_t cp : all) {
      if (cp != ' ' && cp != '\r' && cp != '\n') {
        cps.push_back(cp);
      }
    }
    if (!cps.empty()) {
      lex.emplace(std::move(key), std::move(cps));
    }
  }
  return lex;
}

// Compact fallback English G2P for true OOV words (names, neologisms, acronyms).
std::vector<int32_t> english_oov_to_ipa(const std::string& word) {
  std::vector<int32_t> out;
  out.reserve(word.size() * 2);
  const size_t n = word.size();
  size_t i = 0;
  while (i < n) {
    char c = word[i];
    char next = (i + 1 < n) ? word[i + 1] : '\0';
    if (c == 's' && next == 'h') { out.push_back(0x0283); i += 2; continue; }  // ʃ
    if (c == 'c' && next == 'h') { out.push_back('t'); out.push_back(0x0283); i += 2; continue; }  // tʃ
    if (c == 't' && next == 'h') { out.push_back(0x03B8); i += 2; continue; }  // θ
    if (c == 'p' && next == 'h') { out.push_back('f'); i += 2; continue; }
    if (c == 'n' && next == 'g') { out.push_back(0x014B); i += 2; continue; }  // ŋ
    if (c == 'e' && next == 'e') { out.push_back('i'); out.push_back(0x02D0); i += 2; continue; }  // iː
    if (c == 'o' && next == 'o') { out.push_back('u'); out.push_back(0x02D0); i += 2; continue; }  // uː
    switch (c) {
      case 'a': out.push_back(0x00E6); break;  // æ
      case 'e': out.push_back(0x025B); break;  // ɛ
      case 'i': out.push_back(0x026A); break;  // ɪ
      case 'o': out.push_back(0x0251); break;  // ɑ
      case 'u': out.push_back(0x028C); break;  // ʌ
      case 'c': out.push_back((next == 'e' || next == 'i' || next == 'y') ? 's' : 'k'); break;
      case 'g': out.push_back(0x0261); break;  // ɡ
      case 'j': out.push_back('d'); out.push_back(0x0292); break;  // dʒ
      case 'q': out.push_back('k'); out.push_back('w'); break;
      case 'r': out.push_back(0x0279); break;  // ɹ
      case 'x': out.push_back('k'); out.push_back('s'); break;
      case 'y': out.push_back(i == 0 ? 'j' : 'i'); break;
      case 'b': case 'd': case 'f': case 'h': case 'k': case 'l':
      case 'm': case 'n': case 'p': case 's': case 't': case 'v':
      case 'w': case 'z':
        out.push_back(static_cast<int32_t>(c));
        break;
      default: break;
    }
    ++i;
  }
  return out;
}

std::vector<int32_t> lookup_english_word(const std::string& word, const LexiconMap& lex) {
  auto it = lex.find(word);
  if (it != lex.end()) return it->second;

  // Strip possessive 's
  if (word.size() > 2 && word.substr(word.size() - 2) == "'s") {
    auto stem = lex.find(word.substr(0, word.size() - 2));
    if (stem != lex.end()) {
      auto res = stem->second;
      res.push_back('z');
      return res;
    }
  }
  // Morphological suffix resolution against lexicon (handles e.g. natively -> native + l i).
  struct SuffixRule {
    const char* suffix;
    std::vector<int32_t> add;
  };
  static const std::vector<SuffixRule> kSuffixes = {
      {"ly", {'l', 'i'}},
      {"ness", {'n', 0x0259, 's'}},
      {"ment", {'m', 0x0259, 'n', 't'}},
      {"ing", {0x026A, 0x014B}},
      {"ed", {'d'}},
      {"er", {0x025A}},
      {"est", {0x026A, 's', 't'}},
      {"es", {0x026A, 'z'}},
      {"s", {'s'}},
  };
  for (const auto& rule : kSuffixes) {
    size_t slen = std::strlen(rule.suffix);
    if (word.size() > slen + 2 && word.compare(word.size() - slen, slen, rule.suffix) == 0) {
      std::string base = word.substr(0, word.size() - slen);
      auto stem = lex.find(base);
      if (stem == lex.end()) {
        stem = lex.find(base + "e");  // e.g. creating -> create + ing
      }
      if (stem != lex.end()) {
        auto res = stem->second;
        res.insert(res.end(), rule.add.begin(), rule.add.end());
        return res;
      }
    }
  }
  return english_oov_to_ipa(word);
}

std::vector<std::vector<int32_t>> phonemize_english(
    const std::string& raw_text, const LexiconMap& lex,
    const std::unordered_set<int32_t>& allowed) {
  std::string text = normalize_text_numbers(raw_text, false);
  std::vector<std::vector<int32_t>> sentences;
  std::vector<int32_t> cur;

  auto flush_sentence = [&]() {
    while (!cur.empty() && cur.front() == ' ') cur.erase(cur.begin());
    while (!cur.empty() && cur.back() == ' ') cur.pop_back();
    if (!cur.empty()) {
      sentences.push_back(std::move(cur));
      cur.clear();
    }
  };

  auto push_cp = [&](int32_t cp) {
    if (!allowed.empty() && !allowed.count(cp)) return;
    if (cp == ' ' && (cur.empty() || cur.back() == ' ')) return;
    cur.push_back(cp);
  };

  const size_t n = text.size();
  size_t i = 0;
  while (i < n) {
    unsigned char c = static_cast<unsigned char>(text[i]);
    if (std::isalpha(c)) {
      size_t j = i;
      while (j < n && (std::isalpha(static_cast<unsigned char>(text[j])) ||
                       (text[j] == '\'' && j + 1 < n && std::isalpha(static_cast<unsigned char>(text[j + 1]))))) {
        ++j;
      }
      std::string word = to_lower_ascii(text.substr(i, j - i));
      auto ipa = lookup_english_word(word, lex);
      if (!cur.empty() && cur.back() != ' ' && cur.back() != '(' && cur.back() != '"') {
        push_cp(' ');
      }
      for (int32_t cp : ipa) push_cp(cp);
      i = j;
    } else if (c == '.' || c == '!' || c == '?' || c == '\n' || c == ';') {
      if (c == '.' || c == '!' || c == '?' || c == ';') {
        push_cp(static_cast<int32_t>(c));
      }
      flush_sentence();
      ++i;
    } else if (c == ',' || c == ':') {
      push_cp(static_cast<int32_t>(c));
      push_cp(' ');
      ++i;
    } else if (c == '-' || std::isspace(c)) {
      push_cp(' ');
      ++i;
    } else {
      ++i;
    }
  }
  flush_sentence();
  return sentences;
}

// ------------------------------------------------------------ WAV writer (stdout)

void write_le16(std::vector<uint8_t>& buf, uint16_t v) {
  buf.push_back(static_cast<uint8_t>(v & 0xFF));
  buf.push_back(static_cast<uint8_t>((v >> 8) & 0xFF));
}

void write_le32(std::vector<uint8_t>& buf, uint32_t v) {
  buf.push_back(static_cast<uint8_t>(v & 0xFF));
  buf.push_back(static_cast<uint8_t>((v >> 8) & 0xFF));
  buf.push_back(static_cast<uint8_t>((v >> 16) & 0xFF));
  buf.push_back(static_cast<uint8_t>((v >> 24) & 0xFF));
}

bool write_wav_stdout(const float* samples, int32_t n, int32_t sample_rate) {
  if (!samples || n <= 0 || sample_rate <= 0) return false;
  const uint32_t data_bytes = static_cast<uint32_t>(n) * 2u;
  std::vector<uint8_t> header;
  header.reserve(44);
  header.insert(header.end(), {'R', 'I', 'F', 'F'});
  write_le32(header, 36u + data_bytes);
  header.insert(header.end(), {'W', 'A', 'V', 'E'});
  header.insert(header.end(), {'f', 'm', 't', ' '});
  write_le32(header, 16u);  // PCM chunk size
  write_le16(header, 1u);   // AudioFormat = PCM
  write_le16(header, 1u);   // NumChannels = 1 (mono)
  write_le32(header, static_cast<uint32_t>(sample_rate));
  write_le32(header, static_cast<uint32_t>(sample_rate) * 2u);  // ByteRate
  write_le16(header, 2u);   // BlockAlign
  write_le16(header, 16u);  // BitsPerSample
  header.insert(header.end(), {'d', 'a', 't', 'a'});
  write_le32(header, data_bytes);

  if (std::fwrite(header.data(), 1, header.size(), stdout) != header.size()) return false;

  std::vector<int16_t> pcm(static_cast<size_t>(n));
  for (int32_t i = 0; i < n; ++i) {
    float s = samples[i];
    if (!std::isfinite(s)) s = 0.0f;
    if (s > 1.0f) s = 1.0f;
    if (s < -1.0f) s = -1.0f;
    pcm[static_cast<size_t>(i)] = static_cast<int16_t>(std::lrintf(s * 32767.0f));
  }
  if (std::fwrite(pcm.data(), sizeof(int16_t), pcm.size(), stdout) != pcm.size()) return false;
  return std::fflush(stdout) == 0;
}

// ------------------------------------------------------------ Supertonic 3

// voice is supertonic-<f|m><1..5>-<language>; voice.bin holds F1..F5 then M1..M5.
bool parse_supertonic_voice(const std::string& v, int32_t* sid, std::string* lang) {
  if (v.size() != 16 || !starts_with(v, "supertonic-") || v[13] != '-') return false;
  if ((v[11] != 'f' && v[11] != 'm') || v[12] < '1' || v[12] > '5') return false;
  *sid = (v[11] == 'm' ? 5 : 0) + (v[12] - '1');
  *lang = v.substr(14, 2);
  return std::islower(static_cast<unsigned char>((*lang)[0])) &&
         std::islower(static_cast<unsigned char>((*lang)[1]));
}

int run_supertonic(const fs::path& model_dir, const std::string& voice, const std::string& text,
                   float speed, int32_t num_threads, const std::string& provider) {
  int32_t sid = 0;
  std::string lang;
  if (!parse_supertonic_voice(voice, &sid, &lang)) {
    fail_json("voice_not_configured", "invalid voice identifier", 2);
  }
  const fs::path dir = model_dir / "supertonic-3";
  const char* names[] = {"duration_predictor.int8.onnx", "text_encoder.int8.onnx",
                         "vector_estimator.int8.onnx", "vocoder.int8.onnx",
                         "tts.json", "unicode_indexer.bin", "voice.bin"};
  std::vector<std::string> paths;
  for (const char* name : names) {
    fs::path p = dir / name;
    if (!fs::is_regular_file(p)) {
      fail_json("model_not_provisioned", "voice model files not found", 3);
    }
    paths.push_back(p.string());
  }

  SherpaOnnxOfflineTtsConfig cfg;
  std::memset(&cfg, 0, sizeof(cfg));
  cfg.model.supertonic.duration_predictor = paths[0].c_str();
  cfg.model.supertonic.text_encoder = paths[1].c_str();
  cfg.model.supertonic.vector_estimator = paths[2].c_str();
  cfg.model.supertonic.vocoder = paths[3].c_str();
  cfg.model.supertonic.tts_json = paths[4].c_str();
  cfg.model.supertonic.unicode_indexer = paths[5].c_str();
  cfg.model.supertonic.voice_style = paths[6].c_str();
  cfg.model.num_threads = num_threads;
  cfg.model.provider = provider.c_str();
  cfg.max_num_sentences = 1;

  const SherpaOnnxOfflineTts* tts = SherpaOnnxCreateOfflineTts(&cfg);
  if (!tts) {
    fail_json("engine_failed_to_load", "failed to initialize offline TTS engine", 4);
  }

  SherpaOnnxGenerationConfig gen;
  std::memset(&gen, 0, sizeof(gen));
  gen.sid = sid;
  gen.speed = speed;
  gen.silence_scale = 0.2f;
  gen.num_steps = 8;  // fewer steps are faster but mispronounce more often
  const std::string extra = json{{"lang", lang}}.dump();
  gen.extra = extra.c_str();

  const SherpaOnnxGeneratedAudio* audio =
      SherpaOnnxOfflineTtsGenerateWithConfig(tts, text.c_str(), &gen, nullptr, nullptr);
  if (!audio || audio->n <= 0 || audio->samples == nullptr) {
    fail_json("synthesis_failed", "offline TTS produced empty audio", 5);
  }
  const bool ok = write_wav_stdout(audio->samples, audio->n, audio->sample_rate);
  SherpaOnnxDestroyOfflineTtsGeneratedAudio(audio);
  SherpaOnnxDestroyOfflineTts(tts);
  if (!ok) {
    fail_json("io_error", "failed writing WAV audio", 6);
  }
  return 0;
}

}  // namespace

int main(int argc, char* argv[]) {
  std::string model_dir;
  int32_t num_threads = 2;
  std::string provider = "cpu";

  for (int i = 1; i < argc; ++i) {
    std::string arg = argv[i];
    if (arg == "--model-dir" && i + 1 < argc) {
      model_dir = argv[++i];
    } else if (arg == "--threads" && i + 1 < argc) {
      num_threads = std::atoi(argv[++i]);
    } else if (arg == "--provider" && i + 1 < argc) {
      provider = argv[++i];
    } else if (arg == "--version") {
      std::fprintf(stdout, "fsa-tts-helper sherpa-onnx=%s\n", SherpaOnnxGetVersionStr());
      return 0;
    } else {
      fail_json("invalid_arguments", "unrecognized command-line argument", 2);
    }
  }

  if (model_dir.empty()) {
    fail_json("model_not_provisioned", "missing --model-dir", 2);
  }
  if (num_threads <= 0) {
    num_threads = 2;
  }

  std::string req_line;
  if (!std::getline(std::cin, req_line)) {
    fail_json("invalid_request", "missing JSON request on stdin", 2);
  }

  json req;
  try {
    req = json::parse(req_line);
  } catch (...) {
    fail_json("invalid_request", "malformed JSON request", 2);
  }

  if (!req.is_object() || !req.contains("text") || !req["text"].is_string() ||
      !req.contains("voice") || !req["voice"].is_string()) {
    fail_json("invalid_request", "request must include string text and voice", 2);
  }

  const std::string text = req["text"].get<std::string>();
  const std::string voice = req["voice"].get<std::string>();
  float speed = 1.0f;
  if (req.contains("speed") && req["speed"].is_number()) {
    speed = req["speed"].get<float>();
  }
  if (text.empty()) {
    fail_json("invalid_request", "text must not be empty", 2);
  }
  if (!valid_voice_name(voice)) {
    fail_json("voice_not_configured", "invalid voice identifier", 2);
  }
  if (!std::isfinite(speed) || speed < 0.5f || speed > 2.0f) {
    fail_json("invalid_request", "speed must be within 0.5..2.0", 2);
  }

  if (starts_with(voice, "supertonic-")) {
    return run_supertonic(fs::path(model_dir), voice, text, speed, num_threads, provider);
  }

  fs::path voice_dir = fs::path(model_dir) / voice;
  fs::path model_path = voice_dir / (voice + ".onnx");
  fs::path meta_path = voice_dir / (voice + ".onnx.json");
  fs::path tokens_path = voice_dir / "tokens.txt";
  if (!fs::is_regular_file(model_path) || !fs::is_regular_file(tokens_path)) {
    fail_json("model_not_provisioned", "voice model files not found", 3);
  }

  float noise_scale = 0.667f;
  float noise_scale_w = 0.8f;
  float length_scale = 1.0f;
  if (fs::is_regular_file(meta_path)) {
    try {
      std::ifstream mf(meta_path);
      json meta = json::parse(mf);
      if (meta.contains("inference") && meta["inference"].is_object()) {
        const auto& inf = meta["inference"];
        if (inf.contains("noise_scale") && inf["noise_scale"].is_number()) {
          noise_scale = inf["noise_scale"].get<float>();
        }
        if (inf.contains("noise_w") && inf["noise_w"].is_number()) {
          noise_scale_w = inf["noise_w"].get<float>();
        }
        if (inf.contains("length_scale") && inf["length_scale"].is_number()) {
          length_scale = inf["length_scale"].get<float>();
        }
      }
    } catch (...) {
      // Fall back to standard Piper defaults.
    }
  }

  const bool is_indonesian = starts_with(voice, "id_") || starts_with(voice, "id-");
  std::string lexicon_str;
  if (!is_indonesian) {
    fs::path voice_lex = voice_dir / "lexicon.txt";
    fs::path shared_en_lex = fs::path(model_dir) / "lexicon-en-us.txt";
    if (fs::is_regular_file(voice_lex)) {
      lexicon_str = voice_lex.string();
    } else if (fs::is_regular_file(shared_en_lex)) {
      lexicon_str = shared_en_lex.string();
    } else {
      fail_json("model_not_provisioned", "lexicon file missing for voice", 3);
    }
  }

  SherpaOnnxOfflineTtsConfig cfg;
  std::memset(&cfg, 0, sizeof(cfg));
  std::string model_str = model_path.string();
  std::string tokens_str = tokens_path.string();
  cfg.model.vits.model = model_str.c_str();
  cfg.model.vits.tokens = tokens_str.c_str();
  // Both Indonesian and English pass pre-phonemized codepoints via GenerationConfig,
  // avoiding double lexicon loading and adding OOV morphological/G2P fallback.
  cfg.model.vits.lexicon = "";
  cfg.model.vits.data_dir = "";
  cfg.model.vits.noise_scale = noise_scale;
  cfg.model.vits.noise_scale_w = noise_scale_w;
  cfg.model.vits.length_scale = length_scale;
  cfg.model.num_threads = num_threads;
  cfg.model.debug = 0;
  cfg.model.provider = provider.c_str();
  cfg.max_num_sentences = 1;
  cfg.silence_scale = 0.2f;

  auto allowed = load_allowed_tokens(tokens_path);
  std::vector<std::vector<int32_t>> sentences;
  if (is_indonesian) {
    sentences = phonemize_indonesian(text, allowed);
  } else {
    auto lex = load_english_lexicon(lexicon_str);
    sentences = phonemize_english(text, lex, allowed);
  }
  if (sentences.empty()) {
    fail_json("synthesis_failed", "input produced no phonemizable tokens", 5);
  }

  const SherpaOnnxOfflineTts* tts = SherpaOnnxCreateOfflineTts(&cfg);
  if (!tts) {
    fail_json("engine_failed_to_load", "failed to initialize offline TTS engine", 4);
  }

  SherpaOnnxGenerationConfig gen_cfg;
  std::memset(&gen_cfg, 0, sizeof(gen_cfg));
  gen_cfg.sid = 0;
  gen_cfg.speed = speed;
  gen_cfg.silence_scale = 0.2f;

  std::vector<int32_t> flat;
  std::vector<int32_t> lens;
  lens.reserve(sentences.size());
  for (const auto& s : sentences) {
    lens.push_back(static_cast<int32_t>(s.size()));
    flat.insert(flat.end(), s.begin(), s.end());
  }
  gen_cfg.phoneme_codepoints = flat.data();
  gen_cfg.phoneme_codepoints_lens = lens.data();
  gen_cfg.phoneme_codepoints_num_sentences = static_cast<int32_t>(lens.size());

  const SherpaOnnxGeneratedAudio* audio =
      SherpaOnnxOfflineTtsGenerateWithConfig(tts, "", &gen_cfg, nullptr, nullptr);

  if (!audio || audio->n <= 0 || audio->samples == nullptr) {
    if (audio) SherpaOnnxDestroyOfflineTtsGeneratedAudio(audio);
    SherpaOnnxDestroyOfflineTts(tts);
    fail_json("synthesis_failed", "offline TTS produced empty audio", 5);
  }

  bool ok = write_wav_stdout(audio->samples, audio->n, audio->sample_rate);
  SherpaOnnxDestroyOfflineTtsGeneratedAudio(audio);
  SherpaOnnxDestroyOfflineTts(tts);

  if (!ok) {
    fail_json("io_error", "failed writing WAV audio", 6);
  }
  return 0;
}
