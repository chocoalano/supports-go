// fsa-tts-helper: isolated offline native Text-to-Speech worker for the ESAS Support API (Go).
//
// Uses sherpa-onnx v2.x C API (Apache-2.0, GPL-free) with Supertonic 3 (voices named
// supertonic-<f|m><1..5>-<lang>, model under OpenRAIL-M). Zero Python, zero espeak-ng.
//
// Protocol (stdin/stdout, one synthesis request per isolated process):
//   stdin : one JSON line: {"text":"...","voice":"supertonic-m1-id","speed":1.0}
//   stdout: 16-bit PCM mono WAV bytes (RIFF/WAVE) on exit 0.
//   stderr: sanitized JSON error {"code":"...","message":"..."} on non-zero exit (never logs input text).

#include <nlohmann/json.hpp>
#include <sherpa-onnx/c-api/c-api.h>

#ifdef _WIN32
#include <fcntl.h>
#include <io.h>
#endif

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
#include <string>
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
#ifdef _WIN32
  // stdout carries a WAV file: no newline translation.
  _setmode(_fileno(stdin), _O_BINARY);
  _setmode(_fileno(stdout), _O_BINARY);
#endif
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

  return run_supertonic(fs::path(model_dir), voice, text, speed, num_threads, provider);
}
