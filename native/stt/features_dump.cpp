// Test harness: features_dump <audio.f32> <features.f32>. Not shipped.
#include "features.hpp"

#include <cstdio>

int main(int argc, char** argv) {
  if (argc != 3) return 2;
  std::FILE* in = std::fopen(argv[1], "rb");
  if (!in) return 1;
  std::vector<float> audio;
  float v;
  while (std::fread(&v, sizeof v, 1, in) == 1) audio.push_back(v);
  std::fclose(in);
  size_t frames = 0;
  std::vector<float> features = fsa::FeatureExtractor().compute(audio, frames);
  std::FILE* out = std::fopen(argv[2], "wb");
  if (!out) return 1;
  std::fwrite(features.data(), sizeof(float), features.size(), out);
  std::fclose(out);
  return 0;
}
