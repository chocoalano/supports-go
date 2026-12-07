// Log-mel features, as faster_whisper.feature_extractor.FeatureExtractor computes them with
// NumPy. Apart from main.cpp so it can be tested without CTranslate2 or ONNX Runtime:
// features_dump.cpp + internal/speech/features_parity_test.go hold it to the Python output.
#pragma once

#include "third_party/pocketfft_hdronly.h"

#ifdef __APPLE__
// The BLAS NumPy itself uses here for `mel_filters @ magnitudes`: float32 sums depend on
// their order, so the same library is the only way to the same bits.
#define ACCELERATE_NEW_LAPACK
#include <Accelerate/Accelerate.h>
#endif

#include <algorithm>
#include <cmath>
#include <complex>
#include <cstddef>
#include <cstdint>
#include <vector>

#ifdef FSA_NUMPY_OPENBLAS
// On Linux NumPy's BLAS is the OpenBLAS inside its wheel (64-bit indices, prefixed names).
extern "C" {
void scipy_cblas_sgemv64_(int order, int trans, int64_t m, int64_t n, float alpha, const float* a, int64_t lda,
                          const float* x, int64_t incx, float beta, float* y, int64_t incy);
void scipy_cblas_sgemm64_(int order, int trans_a, int trans_b, int64_t m, int64_t n, int64_t k, float alpha,
                          const float* a, int64_t lda, const float* b, int64_t ldb, float beta, float* c, int64_t ldc);
}
#endif

#ifdef FSA_NUMPY_SVML
#include <immintrin.h>
// Intel's SVML log10 as NumPy carries it, assembled in from svml_z0_log10_s_la.s.
extern "C" __m512 __svml_log10f16(__m512);
#endif

namespace fsa {

constexpr int kSampleRate = 16000;
constexpr int kNFFT = 400;
constexpr int kHop = 160;
constexpr int kNMels = 80;

// -------------------------------------------------------------- log-mel features

#ifdef FSA_NUMPY_SVML
__attribute__((target("avx512f"))) inline void log10_svml(float* values, size_t n) {
  for (size_t i = 0; i < n; i += 16) {
    const size_t left = n - i;
    const __mmask16 used = left >= 16 ? __mmask16(0xFFFF) : __mmask16((1u << left) - 1);
    const __m512 in = _mm512_mask_loadu_ps(_mm512_set1_ps(1.f), used, values + i);
    _mm512_mask_storeu_ps(values + i, used, __svml_log10f16(in));
  }
}
#endif

// np.log10 of float32, in place. It depends on the CPU: with AVX-512 (SKX) NumPy calls SVML,
// whose last bit often differs from libm's, and otherwise libm.
inline void log10_as_numpy(float* values, size_t n) {
#ifdef FSA_NUMPY_SVML
  static const bool skx = __builtin_cpu_supports("avx512f") && __builtin_cpu_supports("avx512cd") &&
                          __builtin_cpu_supports("avx512vl") && __builtin_cpu_supports("avx512bw") &&
                          __builtin_cpu_supports("avx512dq");
  if (skx) return log10_svml(values, n);
#endif
  for (size_t i = 0; i < n; ++i) values[i] = std::log10(values[i]);
}

// faster_whisper.feature_extractor.FeatureExtractor, float32 throughout as in NumPy.
class FeatureExtractor {
 public:
  FeatureExtractor() {
    // get_mel_filters(16000, 400, 80), computed in double and cast, as NumPy does.
    const int n_mels = kNMels;
    const int n_bins = kNFFT / 2 + 1;
    std::vector<double> fftfreqs(n_bins);
    for (int i = 0; i < n_bins; ++i) fftfreqs[i] = double(i) * (double(kSampleRate) / kNFFT) / 1.0;
    // np.fft.rfftfreq(n, d) = arange(0, n//2+1) / (n*d)
    for (int i = 0; i < n_bins; ++i) fftfreqs[i] = double(i) / (double(kNFFT) * (1.0 / kSampleRate));
    const double min_mel = 0.0, max_mel = 45.245640471924965;
    std::vector<double> mels(n_mels + 2), freqs(n_mels + 2);
    for (int i = 0; i < n_mels + 2; ++i) mels[i] = min_mel + (max_mel - min_mel) * i / (n_mels + 1);
    mels[n_mels + 1] = max_mel;
    const double f_min = 0.0, f_sp = 200.0 / 3;
    const double min_log_hz = 1000.0, min_log_mel = (min_log_hz - f_min) / f_sp;
    const double logstep = std::log(6.4) / 27.0;
    for (int i = 0; i < n_mels + 2; ++i) {
      freqs[i] = f_min + f_sp * mels[i];
      if (mels[i] >= min_log_mel) freqs[i] = min_log_hz * std::exp(logstep * (mels[i] - min_log_mel));
    }
    filters_.assign(size_t(n_mels) * n_bins, 0.f);
    for (int m = 0; m < n_mels; ++m) {
      double fd0 = freqs[m + 1] - freqs[m], fd1 = freqs[m + 2] - freqs[m + 1];
      double enorm = 2.0 / (freqs[m + 2] - freqs[m]);
      for (int k = 0; k < n_bins; ++k) {
        double lower = -(freqs[m] - fftfreqs[k]) / fd0;
        double upper = (freqs[m + 2] - fftfreqs[k]) / fd1;
        double w = std::max(0.0, std::min(lower, upper));
        filters_[size_t(m) * n_bins + k] = float(w * enorm);
      }
    }
    window_.resize(kNFFT);
    for (int n = 0; n < kNFFT; ++n)
      window_[n] = float(0.5 - 0.5 * std::cos(2.0 * M_PI * n / double(kNFFT)));  // np.hanning(401)[:-1]
  }

  // Returns (80, frames) row-major and sets `frames`.
  std::vector<float> compute(const std::vector<float>& audio, size_t& frames) const {
    // np.pad(waveform, (0, 160)), then reflect-pad n_fft//2 on both sides.
    const int64_t L = int64_t(audio.size()) + 160;
    const int64_t pad = kNFFT / 2;
    std::vector<float> wav(size_t(L), 0.f);
    std::copy(audio.begin(), audio.end(), wav.begin());
    const int64_t total = L + 2 * pad;
    std::vector<float> padded(static_cast<size_t>(total), 0.f);
    const int64_t period = 2 * (L - 1);
    for (int64_t i = 0; i < total; ++i) {
      int64_t j = i - pad;
      int64_t m = ((j % period) + period) % period;
      if (m >= L) m = period - m;
      padded[size_t(i)] = wav[size_t(m)];
    }
    const int64_t n_frames = 1 + (total - kNFFT) / kHop;
    const int64_t used = n_frames - 1;  // stft[..., :-1]
    frames = size_t(used);
    const int n_bins = kNFFT / 2 + 1;

    std::vector<float> framed(size_t(used) * kNFFT);
    for (int64_t f = 0; f < used; ++f)
      for (int k = 0; k < kNFFT; ++k) framed[size_t(f) * kNFFT + k] = padded[size_t(f * kHop + k)] * window_[k];

    // magnitudes[b][f] = np.abs(stft) ** 2, in the two precisions NumPy 2.2 uses:
    // np.fft.rfft computes a float32 input in double (the result is cast to complex64),
    // and np.abs of complex64 is a scaled hypot with a fused multiply-add - not std::hypot.
    std::vector<float> mag(size_t(used) * n_bins);  // [frame][bin]: NumPy's array is F-ordered
    pocketfft::detail::pocketfft_r<double> plan(kNFFT);
    std::vector<double> line(kNFFT);  // exec() leaves r0, r1, i1, ... r[n/2] here
    for (int64_t f = 0; f < used; ++f) {
      std::copy_n(&framed[size_t(f) * kNFFT], kNFFT, line.begin());
      plan.exec(line.data(), 1.0, true);
      for (int b = 0; b < n_bins; ++b) {
        const float re = float(b == 0 ? line[0] : line[2 * b - 1]);
        const float im = float(b == 0 || b == n_bins - 1 ? 0.0 : line[2 * b]);
        const float big = std::max(std::fabs(re), std::fabs(im));
        const float small = std::min(std::fabs(re), std::fabs(im));
        const float ratio = big > 0.f ? small / big : 0.f;
        const float a = std::sqrt(std::fma(ratio, ratio, 1.f)) * big;
        mag[size_t(f) * n_bins + b] = a * a;
      }
    }

    // mel_spec (80, frames) = filters (80, 201) @ magnitudes (201, frames)
    std::vector<float> out(size_t(kNMels) * used);
#ifdef __APPLE__
    if (used == 1) {
      cblas_sgemv(CblasRowMajor, CblasNoTrans, kNMels, n_bins, 1.f, filters_.data(), n_bins, mag.data(), 1, 0.f,
                  out.data(), 1);
    } else {
      cblas_sgemm(CblasRowMajor, CblasNoTrans, CblasTrans, kNMels, int(used), n_bins, 1.f, filters_.data(), n_bins,
                  mag.data(), n_bins, 0.f, out.data(), int(used));
    }
#elif defined(FSA_NUMPY_OPENBLAS)
    constexpr int row_major = 101, no_trans = 111, trans = 112;  // the CBLAS enum values
    if (used == 1) {
      scipy_cblas_sgemv64_(row_major, no_trans, kNMels, n_bins, 1.f, filters_.data(), n_bins, mag.data(), 1, 0.f,
                           out.data(), 1);
    } else {
      scipy_cblas_sgemm64_(row_major, no_trans, trans, kNMels, used, n_bins, 1.f, filters_.data(), n_bins, mag.data(),
                           n_bins, 0.f, out.data(), used);
    }
#else
    // Not certified against the baseline: there NumPy uses another BLAS.
    for (int m = 0; m < kNMels; ++m)
      for (int64_t f = 0; f < used; ++f) {
        float acc = 0.f;
        for (int b = 0; b < n_bins; ++b) acc += filters_[size_t(m) * n_bins + b] * mag[size_t(f) * n_bins + b];
        out[size_t(m) * used + f] = acc;
      }
#endif
    for (auto& v : out) v = std::max(v, 1e-10f);
    log10_as_numpy(out.data(), out.size());
    float max_log = -INFINITY;
    for (auto v : out) max_log = std::max(max_log, v);
    const float floor_v = max_log - 8.0f;
    for (auto& v : out) v = (std::max(v, floor_v) + 4.0f) / 4.0f;
    return out;
  }

 private:
  std::vector<float> filters_;
  std::vector<float> window_;
};

}  // namespace fsa
