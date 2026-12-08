// fsa-stt-helper: the speech-to-text worker of the ESAS Support API (Go).
//
// A re-implementation, on the CTranslate2 C++ API, of what faster-whisper 1.2.1 does
// around `ctranslate2.models.Whisper` for the call the Python service makes:
//
//   model.transcribe(samples, language=..., beam_size=1, vad_filter=True)
//
// That is: Silero VAD v6 filtering, log-mel features, language detection, the 30 s
// seek loop with timestamp splitting, temperature fallback, prompt conditioning and
// timestamp restoration after VAD. Everything is cited against the Python file it
// mirrors so a reviewer can put the two side by side. Word timestamps, `translate`,
// hotwords, prefix and clip_timestamps are not used by the service and are not here.
//
// Protocol (stdin/stdout, one request at a time, no Python anywhere):
//   request : one JSON line, then `samples` little-endian float32 values.
//   response: one JSON line.
// Logs go to stderr and never carry audio or transcript text.

#include <ctranslate2/models/whisper.h>
#include <ctranslate2/logging.h>
#include <ctranslate2/utils.h>
#include <onnxruntime_cxx_api.h>
#include <nlohmann/json.hpp>
#include <zlib.h>

#include "features.hpp"

#ifdef _WIN32
#include <fcntl.h>
#include <io.h>
#endif

#include <algorithm>
#include <chrono>
#include <cmath>
#include <complex>
#include <cstdint>
#include <cstdio>
#include <cstdlib>
#include <cstring>
#include <filesystem>
#include <fstream>
#include <map>
#include <memory>
#include <set>
#include <sstream>
#include <string>
#include <unordered_map>
#include <vector>

using json = nlohmann::json;
namespace ct2 = ctranslate2;

#ifndef FSA_CT2_VERSION
#define FSA_CT2_VERSION "unknown"
#endif

namespace {

using fsa::FeatureExtractor;
using fsa::kHop;
using fsa::kNFFT;
using fsa::kNMels;
using fsa::kSampleRate;

constexpr int kNbMaxFrames = 3000;   // chunk_length 30 s * 16000 / 160
constexpr double kTimePerFrame = 160.0 / 16000.0;
constexpr double kTimePrecision = 0.02;
constexpr int kInputStride = 2;
constexpr int kFramesPerSecond = 100;
constexpr size_t kMaxLength = 448;

struct Failure {
  std::string code;
  std::string message;
};

double now_ms() {
  using namespace std::chrono;
  return duration<double, std::milli>(steady_clock::now().time_since_epoch()).count();
}

// Python's round(x, n): the correctly rounded decimal of the exact binary value.
double py_round(double x, int digits) {
  char buf[64];
  std::snprintf(buf, sizeof buf, "%.*f", digits, x);
  return std::strtod(buf, nullptr);
}

// ---------------------------------------------------------------- UTF-8 helpers

// Rust's String::from_utf8_lossy, which is what the HF ByteLevel decoder ends with.
std::string utf8_lossy(const std::string& in) {
  std::string out;
  size_t i = 0, n = in.size();
  auto put_replacement = [&] { out += "\xEF\xBF\xBD"; };
  while (i < n) {
    unsigned char c = in[i];
    if (c < 0x80) { out += char(c); ++i; continue; }
    int need = 0;
    unsigned lo = 0x80, hi = 0xBF;
    if (c >= 0xC2 && c <= 0xDF) need = 1;
    else if (c == 0xE0) { need = 2; lo = 0xA0; }
    else if (c >= 0xE1 && c <= 0xEC) need = 2;
    else if (c == 0xED) { need = 2; hi = 0x9F; }
    else if (c >= 0xEE && c <= 0xEF) need = 2;
    else if (c == 0xF0) { need = 3; lo = 0x90; }
    else if (c >= 0xF1 && c <= 0xF3) need = 3;
    else if (c == 0xF4) { need = 3; hi = 0x8F; }
    else { put_replacement(); ++i; continue; }
    size_t j = i + 1;
    int got = 0;
    bool bad = false;
    while (got < need) {
      if (j >= n) { bad = true; break; }
      unsigned char d = in[j];
      unsigned l = (got == 0) ? lo : 0x80, h = (got == 0) ? hi : 0xBF;
      if (d < l || d > h) { bad = true; break; }
      ++j; ++got;
    }
    if (bad) { put_replacement(); i = j; continue; }
    out.append(in, i, j - i);
    i = j;
  }
  return out;
}

std::vector<uint32_t> utf8_codepoints(const std::string& s) {
  std::vector<uint32_t> cps;
  size_t i = 0;
  while (i < s.size()) {
    unsigned char c = s[i];
    uint32_t cp; int len;
    if (c < 0x80) { cp = c; len = 1; }
    else if ((c >> 5) == 6) { cp = c & 0x1F; len = 2; }
    else if ((c >> 4) == 14) { cp = c & 0x0F; len = 3; }
    else { cp = c & 0x07; len = 4; }
    for (int k = 1; k < len && i + k < s.size(); ++k) cp = (cp << 6) | (s[i + k] & 0x3F);
    cps.push_back(cp);
    i += len;
  }
  return cps;
}

std::string cp_to_utf8(uint32_t cp) {
  std::string o;
  if (cp < 0x80) o += char(cp);
  else if (cp < 0x800) { o += char(0xC0 | (cp >> 6)); o += char(0x80 | (cp & 0x3F)); }
  else if (cp < 0x10000) {
    o += char(0xE0 | (cp >> 12)); o += char(0x80 | ((cp >> 6) & 0x3F)); o += char(0x80 | (cp & 0x3F));
  } else {
    o += char(0xF0 | (cp >> 18)); o += char(0x80 | ((cp >> 12) & 0x3F));
    o += char(0x80 | ((cp >> 6) & 0x3F)); o += char(0x80 | (cp & 0x3F));
  }
  return o;
}

bool py_isspace(uint32_t c) {
  return (c >= 9 && c <= 13) || (c >= 0x1C && c <= 0x20) || c == 0x85 || c == 0xA0 || c == 0x1680 ||
         (c >= 0x2000 && c <= 0x200A) || c == 0x2028 || c == 0x2029 || c == 0x202F || c == 0x205F ||
         c == 0x3000;
}

// str.strip() on a valid UTF-8 string.
std::string py_strip(const std::string& s) {
  std::vector<uint32_t> cps = utf8_codepoints(s);
  size_t a = 0, b = cps.size();
  while (a < b && py_isspace(cps[a])) ++a;
  while (b > a && py_isspace(cps[b - 1])) --b;
  std::string o;
  for (size_t i = a; i < b; ++i) o += cp_to_utf8(cps[i]);
  return o;
}

// ------------------------------------------------------------------- tokenizer

// The part of the HF `tokenizers` byte-level BPE the pipeline touches: decode of generated
// ids, and encode of the short, all-punctuation strings `non_speech_tokens` is built from.
class Tokenizer {
 public:
  explicit Tokenizer(const std::string& path) {
    std::ifstream f(path, std::ios::binary);
    if (!f) throw Failure{"model_unreadable", "tokenizer.json cannot be opened"};
    json j = json::parse(f);
    const json& model = j.at("model");
    for (auto it = model.at("vocab").begin(); it != model.at("vocab").end(); ++it) {
      int id = checked_id(it.value());
      vocab_[it.key()] = id;
      if (size_t(id) >= id_to_token_.size()) id_to_token_.resize(id + 1);
      id_to_token_[id] = it.key();
    }
    int rank = 0;
    for (const auto& m : model.at("merges")) {
      std::string a, b;
      if (m.is_string()) {
        std::string s = m.get<std::string>();
        size_t sp = s.find(' ');
        a = s.substr(0, sp);
        b = s.substr(sp + 1);
      } else {
        a = m.at(0).get<std::string>();
        b = m.at(1).get<std::string>();
      }
      ranks_[a + " " + b] = rank++;
    }
    for (const auto& t : j.at("added_tokens")) {
      added_[t.at("content").get<std::string>()] = checked_id(t.at("id"));
    }
    // GPT-2 bytes_to_unicode.
    std::vector<int> bs;
    for (int b = 33; b <= 126; ++b) bs.push_back(b);
    for (int b = 161; b <= 172; ++b) bs.push_back(b);
    for (int b = 174; b <= 255; ++b) bs.push_back(b);
    std::vector<int> cs(bs.begin(), bs.end());
    int n = 0;
    for (int b = 0; b < 256; ++b) {
      if (std::find(bs.begin(), bs.end(), b) == bs.end()) { bs.push_back(b); cs.push_back(256 + n); ++n; }
    }
    for (size_t i = 0; i < bs.size(); ++i) {
      byte_to_char_[bs[i]] = cp_to_utf8(cs[i]);
      char_to_byte_[cs[i]] = bs[i];
    }
  }

  // An id from a file is an index into a table: -1 would write before it.
  static int checked_id(const json& v) {
    long long id = v.get<long long>();
    if (id < 0 || id > 1000000) throw Failure{"model_unreadable", "tokenizer id out of range"};
    return int(id);
  }

  int token_to_id(const std::string& t) const {
    auto a = added_.find(t);
    if (a != added_.end()) return a->second;
    auto v = vocab_.find(t);
    return v == vocab_.end() ? -1 : v->second;
  }

  // Needs a string that the GPT-2 pre-tokenizer regex keeps in one piece.
  std::vector<int> encode_piece(const std::string& text) const {
    std::vector<std::string> parts;
    for (unsigned char b : text) parts.push_back(byte_to_char_[b]);
    while (parts.size() > 1) {
      int best = -1;
      size_t at = 0;
      for (size_t i = 0; i + 1 < parts.size(); ++i) {
        auto it = ranks_.find(parts[i] + " " + parts[i + 1]);
        if (it != ranks_.end() && (best < 0 || it->second < best)) { best = it->second; at = i; }
      }
      if (best < 0) break;
      parts[at] += parts[at + 1];
      parts.erase(parts.begin() + at + 1);
    }
    std::vector<int> ids;
    for (const auto& p : parts) {
      auto it = vocab_.find(p);
      if (it != vocab_.end()) ids.push_back(it->second);
    }
    return ids;
  }

  // tokens below <|endoftext|>, so no special token reaches here.
  std::string decode(const std::vector<size_t>& tokens, size_t eot) const {
    std::string bytes;
    for (size_t t : tokens) {
      if (t >= eot || t >= id_to_token_.size()) continue;
      for (uint32_t cp : utf8_codepoints(id_to_token_[t])) {
        auto it = char_to_byte_.find(cp);
        if (it != char_to_byte_.end()) bytes += char(it->second);
      }
    }
    return utf8_lossy(bytes);
  }

 private:
  std::unordered_map<std::string, int> vocab_;
  std::vector<std::string> id_to_token_;
  std::unordered_map<std::string, int> ranks_;
  std::unordered_map<std::string, int> added_;
  std::string byte_to_char_[256];
  std::unordered_map<uint32_t, int> char_to_byte_;
};

struct Specials {
  int transcribe, translate, sot, sot_lm, sot_prev, eot, no_timestamps, no_speech;
  int timestamp_begin() const { return no_timestamps + 1; }
};

// faster_whisper.tokenizer.Tokenizer.non_speech_tokens
std::vector<int> non_speech_tokens(const Tokenizer& tk) {
  std::vector<std::string> symbols;
  for (const char* s : {"\"", "#", "(", ")", "*", "+", "/", ":", ";", "<", "=", ">", "@", "[", "\\", "]",
                        "^", "_", "`", "{", "|", "}", "~", "\xE3\x80\x8C", "\xE3\x80\x8D",
                        "\xE3\x80\x8E", "\xE3\x80\x8F"})
    symbols.push_back(s);
  for (const char* s : {"<<", ">>", "<<<", ">>>", "--", "---", "-(", "-[", "('", "(\"", "((", "))", "(((",
                        ")))", "[[", "]]", "{{", "}}", "\xE2\x99\xAA\xE2\x99\xAA",
                        "\xE2\x99\xAA\xE2\x99\xAA\xE2\x99\xAA"})
    symbols.push_back(s);
  std::vector<std::string> misc = {"\xE2\x99\xA9", "\xE2\x99\xAA", "\xE2\x99\xAB", "\xE2\x99\xAC",
                                   "\xE2\x99\xAD", "\xE2\x99\xAE", "\xE2\x99\xAF"};
  std::set<int> result;
  result.insert(tk.encode_piece(" -").at(0));
  result.insert(tk.encode_piece(" '").at(0));
  auto visit = [&](const std::string& symbol, bool is_misc) {
    for (const std::string& s : {symbol, " " + symbol}) {
      std::vector<int> t = tk.encode_piece(s);
      if (!t.empty() && (t.size() == 1 || is_misc)) result.insert(t[0]);
    }
  };
  for (const auto& s : symbols) visit(s, false);
  for (const auto& s : misc) visit(s, true);
  return std::vector<int>(result.begin(), result.end());
}

// ------------------------------------------------------------------- Silero VAD

struct SpeechChunk { int64_t start; int64_t end; };

class SileroVad {
 public:
  explicit SileroVad(const std::string& path)
      : env_(ORT_LOGGING_LEVEL_FATAL, "fsa-stt"), memory_(Ort::MemoryInfo::CreateCpu(OrtArenaAllocator, OrtMemTypeDefault)) {
    Ort::SessionOptions opts;
    opts.SetIntraOpNumThreads(1);
    opts.SetInterOpNumThreads(1);
    opts.DisableCpuMemArena();
    opts.SetLogSeverityLevel(4);
    // ONNX Runtime takes wide characters on Windows; filesystem::path gives each platform its own.
    session_ = std::make_unique<Ort::Session>(env_, std::filesystem::path(path).c_str(), opts);
  }

  // faster_whisper.vad.SileroVADModel.__call__, including its in-place edit of the last row.
  std::vector<float> probabilities(const std::vector<float>& padded) {
    const int num = 512, ctx = 64;
    const size_t rows = padded.size() / num;
    std::vector<float> batch(rows * (num + ctx), 0.f);
    for (size_t r = 0; r < rows; ++r) {
      float* dst = &batch[r * (num + ctx)];
      if (r > 0) std::copy(&padded[(r - 1) * num + num - ctx], &padded[(r - 1) * num + num], dst);
      std::copy(&padded[r * num], &padded[r * num + num], dst + ctx);
    }
    // `context[-1] = 0` wrote through a view into the last row of the audio itself.
    if (rows > 0) std::fill(&batch[(rows - 1) * (num + ctx) + ctx + num - ctx], &batch[rows * (num + ctx)], 0.f);

    std::vector<float> h(128, 0.f), c(128, 0.f), out;
    const int64_t state_shape[3] = {1, 1, 128};
    const char* in_names[] = {"input", "h", "c"};
    const char* out_names[] = {"speech_probs", "hn", "cn"};
    const size_t batch_size = 10000;
    for (size_t i = 0; i < rows; i += batch_size) {
      size_t n = std::min(batch_size, rows - i);
      int64_t in_shape[2] = {int64_t(n), num + ctx};
      Ort::Value inputs[3] = {
          Ort::Value::CreateTensor<float>(memory_, &batch[i * (num + ctx)], n * (num + ctx), in_shape, 2),
          Ort::Value::CreateTensor<float>(memory_, h.data(), h.size(), state_shape, 3),
          Ort::Value::CreateTensor<float>(memory_, c.data(), c.size(), state_shape, 3)};
      auto outputs = session_->Run(Ort::RunOptions{nullptr}, in_names, inputs, 3, out_names, 3);
      const float* p = outputs[0].GetTensorData<float>();
      size_t count = outputs[0].GetTensorTypeAndShapeInfo().GetElementCount();
      out.insert(out.end(), p, p + count);
      if (outputs[1].GetTensorTypeAndShapeInfo().GetElementCount() < 128 ||
          outputs[2].GetTensorTypeAndShapeInfo().GetElementCount() < 128)
        throw Failure{"engine_error", "unexpected VAD state shape"};
      const float* hn = outputs[1].GetTensorData<float>();
      const float* cn = outputs[2].GetTensorData<float>();
      std::copy(hn, hn + 128, h.begin());
      std::copy(cn, cn + 128, c.begin());
    }
    return out;
  }

 private:
  Ort::Env env_;
  Ort::MemoryInfo memory_;
  std::unique_ptr<Ort::Session> session_;
};

// faster_whisper.vad.get_speech_timestamps with VadOptions() defaults:
// threshold 0.5, neg_threshold None, min_speech 0 ms, max_speech inf,
// min_silence 2000 ms, speech_pad 400 ms.
std::vector<SpeechChunk> speech_timestamps(SileroVad& vad, const std::vector<float>& audio) {
  const double threshold = 0.5;
  const double neg_threshold = std::max(threshold - 0.15, 0.01);
  const int64_t window = 512;
  const double min_speech_samples = 0.0;
  const double speech_pad_samples = kSampleRate * 400 / 1000.0;
  const double max_speech_samples = INFINITY;
  const double min_silence_samples = kSampleRate * 2000 / 1000.0;
  const double min_silence_at_max = kSampleRate * 98 / 1000.0;
  const int64_t length = int64_t(audio.size());

  std::vector<float> padded(audio);
  padded.resize(audio.size() + size_t(window - length % window), 0.f);
  std::vector<float> probs = vad.probabilities(padded);

  bool triggered = false;
  std::vector<SpeechChunk> speeches;
  bool has_current = false;
  SpeechChunk current{0, 0};
  int64_t temp_end = 0, prev_end = 0, next_start = 0;

  for (size_t idx = 0; idx < probs.size(); ++idx) {
    const double p = probs[idx];
    const int64_t pos = window * int64_t(idx);
    if (p >= threshold && temp_end) {
      temp_end = 0;
      if (next_start < prev_end) next_start = pos;
    }
    if (p >= threshold && !triggered) {
      triggered = true;
      current = {pos, 0};
      has_current = true;
      continue;
    }
    if (triggered && double(pos - current.start) > max_speech_samples) {
      if (prev_end) {
        current.end = prev_end;
        speeches.push_back(current);
        has_current = false;
        current = {0, 0};
        if (next_start < prev_end) triggered = false;
        else { current.start = next_start; has_current = true; }
        prev_end = next_start = temp_end = 0;
      } else {
        current.end = pos;
        speeches.push_back(current);
        has_current = false;
        current = {0, 0};
        prev_end = next_start = temp_end = 0;
        triggered = false;
        continue;
      }
    }
    if (p < neg_threshold && triggered) {
      if (!temp_end) temp_end = pos;
      if (double(pos - temp_end) > min_silence_at_max) prev_end = temp_end;
      if (double(pos - temp_end) < min_silence_samples) continue;
      current.end = temp_end;
      if (double(current.end - current.start) > min_speech_samples) speeches.push_back(current);
      has_current = false;
      current = {0, 0};
      prev_end = next_start = temp_end = 0;
      triggered = false;
      continue;
    }
  }
  if (has_current && double(length - current.start) > min_speech_samples) {
    current.end = length;
    speeches.push_back(current);
  }

  auto floor_div2 = [](int64_t v) { return v >= 0 ? v / 2 : -((-v + 1) / 2); };
  for (size_t i = 0; i < speeches.size(); ++i) {
    if (i == 0) speeches[i].start = int64_t(std::max(0.0, double(speeches[i].start) - speech_pad_samples));
    if (i != speeches.size() - 1) {
      int64_t silence = speeches[i + 1].start - speeches[i].end;
      if (double(silence) < 2 * speech_pad_samples) {
        speeches[i].end += floor_div2(silence);
        speeches[i + 1].start = int64_t(std::max<double>(0.0, double(speeches[i + 1].start - floor_div2(silence))));
      } else {
        speeches[i].end = int64_t(std::min<double>(double(length), double(speeches[i].end) + speech_pad_samples));
        speeches[i + 1].start = int64_t(std::max(0.0, double(speeches[i + 1].start) - speech_pad_samples));
      }
    } else {
      speeches[i].end = int64_t(std::min<double>(double(length), double(speeches[i].end) + speech_pad_samples));
    }
  }
  return speeches;
}

// faster_whisper.vad.SpeechTimestampsMap (time_precision 2)
class SpeechTimestampsMap {
 public:
  explicit SpeechTimestampsMap(const std::vector<SpeechChunk>& chunks) {
    int64_t previous_end = 0, silent = 0;
    for (const auto& c : chunks) {
      silent += c.start - previous_end;
      previous_end = c.end;
      chunk_end_.push_back(c.end - silent);
      silence_before_.push_back(double(silent) / kSampleRate);
    }
  }
  double original_time(double time, bool is_end) const {
    if (chunk_end_.empty()) return py_round(time, 2);
    size_t idx = chunk_index(time, is_end);
    return py_round(silence_before_[idx] + time, 2);
  }

 private:
  size_t chunk_index(double time, bool is_end) const {
    int64_t sample = int64_t(time * kSampleRate);
    if (is_end) {
      for (size_t i = 0; i < chunk_end_.size(); ++i)
        if (chunk_end_[i] == sample) return i;
    }
    size_t pos = std::upper_bound(chunk_end_.begin(), chunk_end_.end(), sample) - chunk_end_.begin();
    return std::min(pos, chunk_end_.size() - 1);
  }
  std::vector<int64_t> chunk_end_;
  std::vector<double> silence_before_;
};

// ------------------------------------------------------------------ the engine

struct Segment {
  double start, end;
  std::vector<size_t> tokens;
};

struct Decode {
  ct2::models::WhisperGenerationResult result;
  double avg_logprob;
  double temperature;
  double compression_ratio;
};

double compression_ratio(const std::string& text) {
  if (text.empty()) return 0.0;
  uLongf cap = compressBound(uLong(text.size()));
  std::vector<Bytef> buf(cap);
  compress2(buf.data(), &cap, reinterpret_cast<const Bytef*>(text.data()), uLong(text.size()), 6);
  return double(text.size()) / double(cap);
}

const char* kLanguages[] = {
    "af","am","ar","as","az","ba","be","bg","bn","bo","br","bs","ca","cs","cy","da","de","el","en","es","et","eu",
    "fa","fi","fo","fr","gl","gu","ha","haw","he","hi","hr","ht","hu","hy","id","is","it","ja","jw","ka","kk","km",
    "kn","ko","la","lb","ln","lo","lt","lv","mg","mi","mk","ml","mn","mr","ms","mt","my","ne","nl","nn","no","oc",
    "pa","pl","ps","pt","ro","ru","sa","sd","si","sk","sl","sn","so","sq","sr","su","sv","sw","ta","te","tg","th",
    "tk","tl","tr","tt","uk","ur","uz","vi","yi","yo","zh","yue"};

struct EngineConfig {
  std::string model_dir;
  std::string vad_model;
  std::string device = "cpu";
  std::string compute_type = "int8";
  size_t threads = 0;
  size_t beam_size = 1;
  size_t max_samples = size_t(kSampleRate) * 3600;
};

struct Timing { double vad_ms = 0, features_ms = 0, detect_ms = 0, decode_ms = 0; };

struct Outcome {
  std::string language;
  double language_probability = 1.0;
  std::vector<std::pair<std::pair<double, double>, std::string>> segments;
  size_t vad_chunks = 0;
  double kept_seconds = 0;
  int windows = 0;
  int fallbacks = 0;
  Timing timing;
};

class Engine {
 public:
  explicit Engine(const EngineConfig& cfg)
      : cfg_(cfg), tokenizer_(cfg.model_dir + "/tokenizer.json") {
    ct2::ReplicaPoolConfig pool;
    pool.num_threads_per_replica = cfg.threads;
    model_ = std::make_unique<ct2::models::Whisper>(
        cfg.model_dir, ct2::str_to_device(cfg.device), parse_compute(cfg.compute_type),
        std::vector<int>{0}, false, pool);
    if (!model_->is_multilingual()) throw Failure{"model_unsupported", "only multilingual models are supported"};
    sp_.transcribe = need("<|transcribe|>");
    sp_.translate = need("<|translate|>");
    sp_.sot = need("<|startoftranscript|>");
    sp_.sot_lm = need("<|startoflm|>");
    sp_.sot_prev = need("<|startofprev|>");
    sp_.eot = need("<|endoftext|>");
    sp_.no_timestamps = need("<|notimestamps|>");
    int ns = tokenizer_.token_to_id("<|nospeech|>");
    sp_.no_speech = ns > 0 ? ns : need("<|nocaptions|>");

    // get_suppressed_tokens(tokenizer, [-1])
    std::set<int> sup;
    for (int t : non_speech_tokens(tokenizer_)) sup.insert(t);
    for (int t : {sp_.transcribe, sp_.translate, sp_.sot, sp_.sot_prev, sp_.sot_lm, sp_.no_speech}) sup.insert(t);
    suppress_.assign(sup.begin(), sup.end());
    vad_ = std::make_unique<SileroVad>(cfg.vad_model);
  }

  size_t suppressed_count() const { return suppress_.size(); }

  Outcome transcribe(std::vector<float> audio, const std::string* language, bool vad_filter) {
    Outcome out;
    double t0 = now_ms();
    std::vector<SpeechChunk> chunks;
    if (vad_filter) {
      chunks = speech_timestamps(*vad_, audio);
      std::vector<float> kept;
      for (const auto& c : chunks)
        kept.insert(kept.end(), audio.begin() + c.start, audio.begin() + std::min<int64_t>(c.end, audio.size()));
      audio.swap(kept);
    }
    out.vad_chunks = chunks.size();
    out.kept_seconds = double(audio.size()) / kSampleRate;
    double t1 = now_ms();
    out.timing.vad_ms = t1 - t0;

    size_t frames = 0;
    std::vector<float> features = fe_.compute(audio, frames);
    double t2 = now_ms();
    out.timing.features_ms = t2 - t1;

    std::string lang;
    if (language == nullptr) {
      auto [l, p] = detect_language(features, frames);
      lang = l;
      out.language_probability = p;
    } else {
      lang = *language;
      out.language_probability = 1.0;
    }
    out.language = lang;
    double t3 = now_ms();
    out.timing.detect_ms = t3 - t2;

    std::vector<std::pair<std::pair<double, double>, std::string>> raw = generate_segments(features, frames, lang, out);
    if (!chunks.empty()) {
      SpeechTimestampsMap map(chunks);
      for (auto& s : raw) {
        s.first.first = map.original_time(s.first.first, false);
        s.first.second = map.original_time(s.first.second, true);
      }
    }
    out.segments = std::move(raw);
    out.timing.decode_ms = now_ms() - t3;
    return out;
  }

  static bool language_supported(const std::string& l) {
    for (const char* c : kLanguages) if (l == c) return true;
    return false;
  }

 private:
  static ct2::ComputeType parse_compute(const std::string& s) {
    if (s == "int8") return ct2::ComputeType::INT8;
    if (s == "int8_float32") return ct2::ComputeType::INT8_FLOAT32;
    if (s == "float32") return ct2::ComputeType::FLOAT32;
    if (s == "default") return ct2::ComputeType::DEFAULT;
    if (s == "auto") return ct2::ComputeType::AUTO;
    if (s == "float16") return ct2::ComputeType::FLOAT16;
    if (s == "int16") return ct2::ComputeType::INT16;
    throw Failure{"invalid_config", "unknown compute type " + s};
  }

  int need(const std::string& token) {
    int id = tokenizer_.token_to_id(token);
    if (id < 0) throw Failure{"model_unsupported", "tokenizer lacks " + token};
    return id;
  }

  // pad_or_trim(features[:, from:from+length]) -> (1, 80, 3000)
  static ct2::StorageView window(const std::vector<float>& features, size_t frames, size_t from, size_t length) {
    std::vector<float> w(size_t(kNMels) * kNbMaxFrames, 0.f);
    size_t n = std::min<size_t>(length, kNbMaxFrames);
    for (int m = 0; m < kNMels; ++m)
      for (size_t f = 0; f < n; ++f) w[size_t(m) * kNbMaxFrames + f] = features[size_t(m) * frames + from + f];
    return ct2::StorageView(ct2::Shape{1, kNMels, kNbMaxFrames}, w);
  }

  // WhisperModel.detect_language(features[..., 0:], language_detection_segments=1, threshold=0.5)
  std::pair<std::string, double> detect_language(const std::vector<float>& features, size_t frames) {
    size_t length = std::min<size_t>(frames, kNbMaxFrames);
    ct2::StorageView enc = model_->encode(window(features, frames, 0, length), false).get();
    auto results = model_->detect_language(enc)[0].get();
    std::stable_sort(results.begin(), results.end(),
                     [](const auto& a, const auto& b) { return a.second > b.second; });
    const std::string& token = results.at(0).first;
    // "<|id|>" -> "id"; above 0.5 it is taken, and below it the single segment's vote is the same language.
    return {token.substr(2, token.size() - 4), double(results[0].second)};
  }

  std::vector<size_t> prompt_for(const std::vector<size_t>& previous, int language_token) const {
    std::vector<size_t> prompt;
    if (!previous.empty()) {
      prompt.push_back(sp_.sot_prev);
      size_t keep = kMaxLength / 2 - 1;
      size_t from = previous.size() > keep ? previous.size() - keep : 0;
      prompt.insert(prompt.end(), previous.begin() + from, previous.end());
    }
    prompt.push_back(sp_.sot);
    prompt.push_back(language_token);
    prompt.push_back(sp_.transcribe);
    return prompt;
  }

  // WhisperModel.generate_with_fallback, temperatures (0.0, 0.2, ..., 1.0), thresholds as defaults.
  Decode generate_with_fallback(const ct2::StorageView& enc, const std::vector<size_t>& prompt, int& fallbacks) {
    const double temperatures[] = {0.0, 0.2, 0.4, 0.6, 0.8, 1.0};
    const double cr_threshold = 2.4, lp_threshold = -1.0, ns_threshold = 0.6;
    std::vector<Decode> all, below;
    Decode last{};
    double last_temperature = 0;
    for (double temperature : temperatures) {
      last_temperature = temperature;
      ct2::models::WhisperOptions o;
      if (temperature > 0) {
        o.beam_size = 1;
        o.num_hypotheses = 5;  // best_of
        o.sampling_topk = 0;
        o.sampling_temperature = float(temperature);
      } else {
        o.beam_size = cfg_.beam_size;
        o.patience = 1;
      }
      o.length_penalty = 1;
      o.repetition_penalty = 1;
      o.no_repeat_ngram_size = 0;
      o.max_length = kMaxLength;
      o.return_scores = true;
      o.return_no_speech_prob = true;
      o.suppress_blank = true;
      o.suppress_tokens = suppress_;
      o.max_initial_timestamp_index = 50;  // round(1.0 / 0.02)

      auto result = model_->generate(enc, std::vector<std::vector<size_t>>{prompt}, o)[0].get();
      if (result.sequences_ids.empty() || result.scores.empty())
        throw Failure{"engine_error", "the model returned no sequence"};
      const auto& tokens = result.sequences_ids[0];
      double seq_len = double(tokens.size());
      double cum = double(result.scores[0]) * seq_len;  // seq_len ** length_penalty(1)
      double avg = cum / (seq_len + 1);
      std::string text = py_strip(tokenizer_.decode(tokens, sp_.eot));
      double cr = compression_ratio(text);

      Decode d{result, avg, temperature, cr};
      all.push_back(d);
      bool needs_fallback = false;
      if (cr > cr_threshold) needs_fallback = true;
      else below.push_back(d);
      if (avg < lp_threshold) needs_fallback = true;
      if (result.no_speech_prob > ns_threshold && avg < lp_threshold) needs_fallback = false;  // silence
      last = d;
      if (!needs_fallback) return d;
      ++fallbacks;
    }
    const auto& pool = below.empty() ? all : below;
    size_t best = 0;
    for (size_t i = 1; i < pool.size(); ++i)
      if (pool[i].avg_logprob > pool[best].avg_logprob) best = i;
    Decode d = pool[best];
    d.temperature = last_temperature;
    return d;
  }

  // WhisperModel._split_segments_by_timestamps
  void split_segments(const std::vector<size_t>& tokens, double time_offset, int64_t segment_size,
                      double segment_duration, int64_t& seek, std::vector<Segment>& out) const {
    const size_t ts_begin = size_t(sp_.timestamp_begin());
    const size_t n = tokens.size();
    bool single_timestamp_ending = n >= 2 && tokens[n - 2] < ts_begin && ts_begin <= tokens[n - 1];
    std::vector<size_t> consecutive;
    for (size_t i = 1; i < n; ++i)
      if (tokens[i] >= ts_begin && tokens[i - 1] >= ts_begin) consecutive.push_back(i);
    if (!consecutive.empty()) {
      std::vector<size_t> slices = consecutive;
      if (single_timestamp_ending) slices.push_back(n);
      size_t last_slice = 0;
      for (size_t cur : slices) {
        std::vector<size_t> sliced(tokens.begin() + last_slice, tokens.begin() + cur);
        int64_t sp = int64_t(sliced.front()) - int64_t(ts_begin);
        int64_t ep = int64_t(sliced.back()) - int64_t(ts_begin);
        out.push_back({time_offset + double(sp) * kTimePrecision, time_offset + double(ep) * kTimePrecision, sliced});
        last_slice = cur;
      }
      if (single_timestamp_ending) {
        seek += segment_size;
      } else {
        int64_t last_pos = int64_t(tokens[last_slice - 1]) - int64_t(ts_begin);
        seek += last_pos * kInputStride;
      }
    } else {
      double duration = segment_duration;
      int64_t last_ts = -1;
      bool any = false;
      for (size_t t : tokens)
        if (t >= ts_begin) { last_ts = int64_t(t); any = true; }
      if (any && size_t(last_ts) != ts_begin) duration = double(last_ts - int64_t(ts_begin)) * kTimePrecision;
      out.push_back({time_offset, time_offset + duration, tokens});
      seek += segment_size;
    }
  }

  // WhisperModel.generate_segments with word_timestamps off, one clip (0, content_frames).
  std::vector<std::pair<std::pair<double, double>, std::string>> generate_segments(
      const std::vector<float>& features, size_t frames, const std::string& language, Outcome& stats) {
    std::vector<std::pair<std::pair<double, double>, std::string>> result;
    const int64_t content_frames = int64_t(frames) - 1;
    int lang_token = tokenizer_.token_to_id("<|" + language + "|>");
    if (lang_token < 0) throw Failure{"language_not_supported", language};

    int64_t seek = 0;
    const int64_t clip_end = content_frames;
    std::vector<size_t> all_tokens;
    size_t prompt_reset_since = 0;
    int stalls = 0;
    while (seek < clip_end) {
      const int64_t started_at = seek;
      double time_offset = double(seek) * kTimePerFrame;
      int64_t segment_size = std::min<int64_t>({kNbMaxFrames, content_frames - seek, clip_end - seek});
      double segment_duration = double(segment_size) * kTimePerFrame;
      ++stats.windows;

      std::vector<size_t> previous(all_tokens.begin() + prompt_reset_since, all_tokens.end());
      ct2::StorageView enc = model_->encode(window(features, frames, size_t(seek), size_t(segment_size)), false).get();
      std::vector<size_t> prompt = prompt_for(previous, lang_token);
      Decode d = generate_with_fallback(enc, prompt, stats.fallbacks);

      // no-speech check (no_speech_threshold 0.6, log_prob_threshold -1.0)
      bool should_skip = double(d.result.no_speech_prob) > 0.6;
      if (d.avg_logprob > -1.0) should_skip = false;
      if (should_skip) { seek += segment_size; continue; }

      const std::vector<size_t>& tokens = d.result.sequences_ids[0];
      std::vector<Segment> current;
      split_segments(tokens, time_offset, segment_size, segment_duration, seek, current);
      // A last timestamp of 0 leaves the window where it was. A re-read may differ (the
      // prompt grows), but not for ever.
      if (seek > started_at) stalls = 0;
      else if (++stalls >= 3) { seek = started_at + segment_size; stalls = 0; }
      for (auto& s : current) {
        std::string text = tokenizer_.decode(s.tokens, sp_.eot);
        if (s.start == s.end || py_strip(text).empty()) continue;
        all_tokens.insert(all_tokens.end(), s.tokens.begin(), s.tokens.end());
        result.push_back({{s.start, s.end}, text});
      }
      if (d.temperature > 0.5) prompt_reset_since = all_tokens.size();  // prompt_reset_on_temperature
    }
    return result;
  }

  EngineConfig cfg_;
  Tokenizer tokenizer_;
  Specials sp_{};
  std::vector<int> suppress_;
  std::unique_ptr<ct2::models::Whisper> model_;
  std::unique_ptr<SileroVad> vad_;
  FeatureExtractor fe_;
};

// -------------------------------------------------------------------- protocol

void reply(const json& j) {
  std::string s = j.dump(-1, ' ', false, json::error_handler_t::replace);
  s += '\n';
  std::fwrite(s.data(), 1, s.size(), stdout);
  std::fflush(stdout);
}

bool read_line(std::string& line, size_t cap) {
  line.clear();
  int c;
  while ((c = std::fgetc(stdin)) != EOF) {
    if (c == '\n') return true;
    if (line.size() >= cap) throw Failure{"invalid_request", "request header too long"};
    line += char(c);
  }
  return !line.empty();
}

}  // namespace

int main(int argc, char** argv) {
#ifdef _WIN32
  // The pipes carry raw samples and exact bytes: no newline translation, no end-of-file at 0x1A.
  _setmode(_fileno(stdin), _O_BINARY);
  _setmode(_fileno(stdout), _O_BINARY);
#endif
  EngineConfig cfg;
  for (int i = 1; i < argc; ++i) {
    std::string a = argv[i];
    auto next = [&]() -> std::string {
      if (i + 1 >= argc) { std::fprintf(stderr, "missing value for %s\n", a.c_str()); std::exit(2); }
      return argv[++i];
    };
    if (a == "--model-dir") cfg.model_dir = next();
    else if (a == "--vad-model") cfg.vad_model = next();
    else if (a == "--device") cfg.device = next();
    else if (a == "--compute-type") cfg.compute_type = next();
    else if (a == "--threads") cfg.threads = size_t(std::stoul(next()));
    else if (a == "--beam-size") cfg.beam_size = size_t(std::stoul(next()));
    else if (a == "--max-samples") cfg.max_samples = size_t(std::stoull(next()));
    else { std::fprintf(stderr, "unknown argument %s\n", a.c_str()); return 2; }
  }
  if (cfg.model_dir.empty() || cfg.vad_model.empty()) {
    std::fprintf(stderr, "usage: fsa-stt-helper --model-dir DIR --vad-model FILE [--compute-type int8] [--threads N]\n");
    return 2;
  }

  std::unique_ptr<Engine> engine;
  double load_started = now_ms();
  try {
    ct2::set_log_level(ct2::LogLevel::Error);
    engine = std::make_unique<Engine>(cfg);
  } catch (const Failure& f) {
    reply({{"event", "failed"}, {"code", f.code}, {"message", f.message}});
    return 3;
  } catch (const std::exception& e) {
    std::fprintf(stderr, "load failed: %s\n", e.what());
    reply({{"event", "failed"}, {"code", "engine_failed_to_load"}, {"message", "model could not be loaded"}});
    return 3;
  }
  reply({{"event", "ready"},
         {"protocol", 1},
         {"ctranslate2", FSA_CT2_VERSION},
         {"onnxruntime", OrtGetApiBase()->GetVersionString()},
         {"compute_type", cfg.compute_type},
         {"suppressed_tokens", engine->suppressed_count()},
         {"load_ms", int64_t(now_ms() - load_started)}});

  std::string line;
  for (;;) {
    json req;
    std::string id;
    bool framed = true;  // false while the request's samples are still in the stream
    try {
      if (!read_line(line, 1 << 20)) break;
      req = json::parse(line);
      id = req.value("id", std::string());
      std::string op = req.at("op").get<std::string>();
      if (op == "ping") { reply({{"id", id}, {"ok", true}, {"loaded", true}}); continue; }
      if (op == "shutdown") { reply({{"id", id}, {"ok", true}}); break; }
      if (op != "transcribe") throw Failure{"invalid_request", "unknown op"};

      framed = false;
      if (!req.at("samples").is_number_unsigned()) throw Failure{"invalid_request", "samples must be a count"};
      size_t samples = req.at("samples").get<size_t>();
      if (samples > cfg.max_samples) throw Failure{"audio_too_long", "too many samples"};
      std::vector<float> audio(samples);
      if (samples && std::fread(audio.data(), sizeof(float), samples, stdin) != samples)
        throw Failure{"invalid_request", "short audio payload"};
      framed = true;
      std::unique_ptr<std::string> language;
      if (req.contains("language") && !req["language"].is_null()) {
        language = std::make_unique<std::string>(req["language"].get<std::string>());
        if (!Engine::language_supported(*language)) throw Failure{"language_not_supported", *language};
      }
      bool vad = req.value("vad", true);

      double t0 = now_ms();
      Outcome o = engine->transcribe(std::move(audio), language.get(), vad);
      json segs = json::array();
      for (const auto& s : o.segments)
        segs.push_back({{"start", py_round(s.first.first, 3)}, {"end", py_round(s.first.second, 3)},
                        {"text", py_strip(s.second)}});
      reply({{"id", id}, {"ok", true}, {"language", o.language},
             {"language_probability", o.language_probability}, {"segments", segs},
             {"stats", {{"vad_chunks", o.vad_chunks}, {"kept_seconds", o.kept_seconds}, {"windows", o.windows},
                        {"fallbacks", o.fallbacks}, {"vad_ms", o.timing.vad_ms},
                        {"features_ms", o.timing.features_ms}, {"detect_ms", o.timing.detect_ms},
                        {"decode_ms", o.timing.decode_ms}, {"total_ms", now_ms() - t0}}}});
    } catch (const Failure& f) {
      reply({{"id", id}, {"ok", false}, {"code", f.code}, {"message", f.message}});
      if (!framed || f.code == "invalid_request") return 4;  // misframed: the caller must restart us
    } catch (const json::exception& e) {
      reply({{"id", id}, {"ok", false}, {"code", "invalid_request"}, {"message", "malformed request"}});
      return 4;
    } catch (const std::exception& e) {
      std::fprintf(stderr, "request failed: %s\n", e.what());
      reply({{"id", id}, {"ok", false}, {"code", "engine_error"}, {"message", "transcription failed"}});
      if (!framed) return 4;
    }
  }
  return 0;
}
