// fsa-pdfium-worker: the PDF reader of the Go OCR service, in a process of its own.
//
//     fsa-pdfium-worker --cpu-seconds N --memory-mb M
//
// PDFium parses a file it was handed by a stranger. If that file finds a bug in it, the damage
// is this process's and no one else's: it has no key and no network use, limits on CPU, memory,
// open files and core dumps, and a parent that kills it with its whole process group.
//
// The protocol is the one of the baseline's app/services/ocr/pdf_worker.py: one JSON object per
// line on stdin; one JSON line per answer on a private copy of stdout, followed by a frame of
// raw bytes when the answer can be large. Standard output and error point at /dev/null.
//
// Only PDFium is here. Every call is the one pypdfium2 makes for the baseline's pdf.py; what is
// done with the answers (words, lines, boxes) is Go's: internal/ocr.

#include <fpdf_edit.h>
#include <fpdf_searchex.h>
#include <fpdf_text.h>
#include <fpdfview.h>
#include <nlohmann/json.hpp>

#ifdef _WIN32
#define NOMINMAX
#define WIN32_LEAN_AND_MEAN
#include <windows.h>
#include <io.h>
#else
#include <sys/resource.h>
#endif
#include <sys/stat.h>
#include <sys/types.h>
#include <fcntl.h>
#include <unistd.h>

#include <algorithm>
#include <cerrno>
#include <cmath>
#include <cstdint>
#include <cstdlib>
#include <string>
#include <vector>

using json = nlohmann::json;

namespace {

constexpr size_t kMaxRequestLine = 1024 * 1024;
constexpr int kMaxFormDepth = 15;           // pypdfium2 get_objects(max_depth=15)
constexpr int kMaxTextChars = 4'000'000;    // a page beyond this is not text anybody reads
constexpr long kMaxPageObjects = 2'000'000; // forms may name each other: walked a bounded number of times

struct Failure {
  const char* code;  // "password", "decode", "failed"
};

struct Document {
  FPDF_DOCUMENT raw = nullptr;
  ~Document() {
    if (raw) FPDF_CloseDocument(raw);
  }
};

struct Page {
  FPDF_PAGE raw;
  Page(const Document& document, int index) : raw(FPDF_LoadPage(document.raw, index)) {
    if (!raw) throw Failure{"failed"};
  }
  ~Page() { FPDF_ClosePage(raw); }
  Page(const Page&) = delete;
  Page& operator=(const Page&) = delete;
};

struct TextPage {
  FPDF_TEXTPAGE raw;
  explicit TextPage(const Page& page) : raw(FPDFText_LoadPage(page.raw)) {
    if (!raw) throw Failure{"failed"};
  }
  ~TextPage() { FPDFText_ClosePage(raw); }
  TextPage(const TextPage&) = delete;
  TextPage& operator=(const TextPage&) = delete;
};

struct Bitmap {
  FPDF_BITMAP raw;
  ~Bitmap() {
    if (raw) FPDFBitmap_Destroy(raw);
  }
};

int out_fd = -1;

void write_all(const void* data, size_t size) {
  const char* at = static_cast<const char*>(data);
  while (size > 0) {
    // Windows' write takes at most an int's worth at a time.
    const auto n = ::write(out_fd, at, static_cast<unsigned>(std::min<size_t>(size, 1u << 28)));
    if (n < 0) {
      if (errno == EINTR) continue;
      std::_Exit(3);  // nobody is reading
    }
    at += n;
    size -= static_cast<size_t>(n);
  }
}

void answer(json head, const void* frame, size_t size) {
  head["binary"] = size;
  std::string line = head.dump();
  line.push_back('\n');
  write_all(line.data(), line.size());
  if (size) write_all(frame, size);
}

void reply(const json& result) { answer({{"ok", true}, {"result", result}}, nullptr, 0); }
void refuse(const char* error) { answer({{"ok", false}, {"error", error}}, nullptr, 0); }

// ---------------------------------------------------------------------------------------------

int open_document(Document& document, const std::string& path) {
  if (document.raw) throw Failure{"failed"};
  document.raw = FPDF_LoadDocument(path.c_str(), nullptr);
  const int pages = document.raw ? FPDF_GetPageCount(document.raw) : 0;
  if (pages < 1) {
    throw Failure{FPDF_GetLastError() == FPDF_ERR_PASSWORD ? "password" : "decode"};
  }
  return pages;
}

// The area pictures cover, summed over the page's objects and, as pypdfium2 does, over those
// inside form objects. false: PDFium could not list them; what was summed so far stands.
bool cover(FPDF_PAGE page, FPDF_PAGEOBJECT form, int level, double& covered, long& budget) {
  const int count = form ? FPDFFormObj_CountObjects(form) : FPDFPage_CountObjects(page);
  if (count < 0) return false;
  for (int i = 0; i < count; ++i) {
    if (--budget < 0) return false;
    FPDF_PAGEOBJECT object = form ? FPDFFormObj_GetObject(form, static_cast<unsigned long>(i))
                                  : FPDFPage_GetObject(page, i);
    if (!object) return false;
    const int type = FPDFPageObj_GetType(object);
    if (type == FPDF_PAGEOBJ_IMAGE) {
      float left = 0, bottom = 0, right = 0, top = 0;
      if (!FPDFPageObj_GetBounds(object, &left, &bottom, &right, &top)) return false;
      covered += std::max(static_cast<double>(right) - static_cast<double>(left), 0.0) *
                 std::max(static_cast<double>(top) - static_cast<double>(bottom), 0.0);
    }
    if (type == FPDF_PAGEOBJ_FORM && level < kMaxFormDepth - 1) {
      if (!cover(page, object, level + 1, covered, budget)) return false;
    }
  }
  return true;
}

void info(const Document& document, int index) {
  Page page(document, index);
  const double width = FPDF_GetPageWidthF(page.raw);
  const double height = FPDF_GetPageHeightF(page.raw);
  const double area = std::max(width * height, 1e-9);
  double covered = 0.0;
  long budget = kMaxPageObjects;
  cover(page.raw, nullptr, 0, covered, budget);
  reply({{"width_pt", width}, {"height_pt", height}, {"image_coverage", std::min(covered / area, 1.0)}});
}

// The page's text as UTF-16 units, as pypdfium2's get_text_range reads it: characters PDFium
// leaves out at either end are skipped before it is asked for the rest.
std::vector<unsigned short> text_units(FPDF_TEXTPAGE text, int count) {
  int first = 0, last = count - 1, start = -1, end = -1;
  while (first <= last && (start = FPDFText_GetTextIndexFromCharIndex(text, first)) == -1) ++first;
  while (first <= last && (end = FPDFText_GetTextIndexFromCharIndex(text, last)) == -1) --last;
  if (first > last || end < start) return {};

  const int capacity = end + 2 - start;  // including the terminator
  std::vector<unsigned short> buffer(static_cast<size_t>(capacity) + 1, 0);
  const int written = FPDFText_GetText(text, first, last - first + 1, buffer.data());
  if (written < 1 || written > capacity) throw Failure{"failed"};
  buffer.resize(static_cast<size_t>(written) - 1);
  return buffer;
}

// For each unit, the PDFium character it came from; empty when that cannot be established.
std::vector<int> places(FPDF_TEXTPAGE text, int units, int count) {
  if (units == 0 || FPDFText_GetCharIndexFromTextIndex(text, units) != -1) return {};
  std::vector<int> out(static_cast<size_t>(units));
  if (units == count && FPDFText_GetCharIndexFromTextIndex(text, units - 1) == count - 1) {
    for (int i = 0; i < units; ++i) out[static_cast<size_t>(i)] = i;
    return out;
  }
  for (int i = 0; i < units; ++i) {
    const int at = FPDFText_GetCharIndexFromTextIndex(text, i);
    if (at < 0 || at >= count || (i > 0 && at <= out[static_cast<size_t>(i) - 1])) return {};
    out[static_cast<size_t>(i)] = at;
  }
  return out;
}

void native(const Document& document, int index) {
  Page page(document, index);
  TextPage text(page);
  const int count = FPDFText_CountChars(text.raw);
  if (count < 0 || count > kMaxTextChars) throw Failure{"failed"};

  std::vector<unsigned short> units;
  if (count > 0) units = text_units(text.raw, count);

  FS_RECTF bbox{};
  if (!FPDF_GetPageBoundingBox(page.raw, &bbox)) throw Failure{"failed"};
  const int turn = FPDFPage_GetRotation(page.raw);
  if (turn < 0 || turn > 3) throw Failure{"failed"};

  const std::vector<int> at = places(text.raw, static_cast<int>(units.size()), count);
  json boxes = nullptr;
  if (!at.empty()) {
    boxes = json::array();
    for (int character : at) {
      double left = 0, right = 0, bottom = 0, top = 0;
      if (FPDFText_GetCharBox(text.raw, character, &left, &right, &bottom, &top)) {
        boxes.push_back({left, bottom, right, top});
      } else {
        boxes.push_back(nullptr);  // matters only if this character is one that is shown
      }
    }
  }

  const std::string frame =
      json{{"units", units},
           {"boxes", boxes},
           {"bbox", {bbox.left, bbox.bottom, bbox.right, bbox.top}},
           {"rotation", turn * 90}}
          .dump();
  answer({{"ok", true}, {"result", {{"framed", "json"}}}}, frame.data(), frame.size());
}

// The displayed page as 8-bit gray: pypdfium2's render(scale, may_draw_forms=False) into BGR,
// then OpenCV's COLOR_BGR2GRAY (its 15-bit fixed-point weights), then the white-out.
void render(const Document& document, int index, int dpi, const json& white_out, double max_pixels) {
  if (dpi < 1 || dpi > 2400) throw Failure{"failed"};
  Page page(document, index);
  const double scale = static_cast<double>(dpi) / 72.0;
  const double w = std::ceil(static_cast<double>(FPDF_GetPageWidthF(page.raw)) * scale);
  const double h = std::ceil(static_cast<double>(FPDF_GetPageHeightF(page.raw)) * scale);
  // In doubles, before any cast: a page may say it is infinitely large, or NaN.
  if (!(w >= 1 && h >= 1 && w <= 1e8 && h <= 1e8 && w * h <= max_pixels && w * 3 <= 2e9)) {
    throw Failure{"failed"};
  }
  const int width = static_cast<int>(w), height = static_cast<int>(h), stride = width * 3;

  std::vector<unsigned char> bgr(static_cast<size_t>(stride) * static_cast<size_t>(height));
  Bitmap bitmap{FPDFBitmap_CreateEx(width, height, FPDFBitmap_BGR, bgr.data(), stride)};
  if (!bitmap.raw) throw Failure{"failed"};
  FPDFBitmap_FillRect(bitmap.raw, 0, 0, width, height, 0xFFFFFFFF);
  FPDF_RenderPageBitmap(bitmap.raw, page.raw, 0, 0, width, height, 0, FPDF_ANNOT);

  std::vector<unsigned char> gray(static_cast<size_t>(width) * static_cast<size_t>(height));
  for (int y = 0; y < height; ++y) {
    const unsigned char* in = bgr.data() + static_cast<size_t>(y) * static_cast<size_t>(stride);
    unsigned char* to = gray.data() + static_cast<size_t>(y) * static_cast<size_t>(width);
    for (int x = 0; x < width; ++x, in += 3) {
      to[x] = static_cast<unsigned char>((in[0] * 3735u + in[1] * 19235u + in[2] * 9798u + (1u << 14)) >> 15);
    }
  }

  for (const json& box : white_out) {
    const double bx = box.at(0).get<double>(), by = box.at(1).get<double>();
    const double bw = box.at(2).get<double>(), bh = box.at(3).get<double>();
    // A little margin: a pixel of a glyph's edge left behind is read as a character.
    auto within = [](double v, int limit) {
      return static_cast<int>(std::min(std::max(std::trunc(v), -10.0), static_cast<double>(limit) + 10.0));
    };
    const int x0 = std::max(within(bx * width, width) - 2, 0);
    const int y0 = std::max(within(by * height, height) - 2, 0);
    const int x1 = std::min(within((bx + bw) * width, width) + 3, width);
    const int y1 = std::min(within((by + bh) * height, height) + 3, height);
    for (int y = y0; y < y1 && x0 < x1; ++y) {
      unsigned char* row = gray.data() + static_cast<size_t>(y) * static_cast<size_t>(width);
      std::fill(row + x0, row + x1, static_cast<unsigned char>(255));
    }
  }

  answer({{"ok", true}, {"result", {{"shape", {height, width}}}}}, gray.data(), gray.size());
}

// ---------------------------------------------------------------------------------------------

#ifdef _WIN32
constexpr const char* kNull = "NUL";

// A job object around this process alone: committed memory and CPU time are bounded as the
// rlimits bound them elsewhere, and no second process may be started. The handle is never closed,
// so the limits last as long as the process. false: the limits could not be put on.
bool confine(long cpu_seconds, long memory_mb) {
  // A crash must not stop to show a dialog, nor offer to keep a dump of someone's pages.
  SetErrorMode(SEM_FAILCRITICALERRORS | SEM_NOGPFAULTERRORBOX);
  // The pipes carry bytes: no newline translation.
  if (_setmode(0, _O_BINARY) < 0 || _setmode(1, _O_BINARY) < 0) return false;
  HANDLE job = CreateJobObjectW(nullptr, nullptr);
  if (!job) return false;
  JOBOBJECT_EXTENDED_LIMIT_INFORMATION info{};
  info.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_PROCESS_MEMORY | JOB_OBJECT_LIMIT_PROCESS_TIME |
                                          JOB_OBJECT_LIMIT_ACTIVE_PROCESS |
                                          JOB_OBJECT_LIMIT_DIE_ON_UNHANDLED_EXCEPTION;
  info.BasicLimitInformation.PerProcessUserTimeLimit.QuadPart = cpu_seconds * 10'000'000LL;  // 100 ns units
  info.BasicLimitInformation.ActiveProcessLimit = 1;
  info.ProcessMemoryLimit = static_cast<SIZE_T>(memory_mb) * 1024 * 1024;
  return SetInformationJobObject(job, JobObjectExtendedLimitInformation, &info, sizeof info) &&
         AssignProcessToJobObject(job, GetCurrentProcess());
}
#else
constexpr const char* kNull = "/dev/null";

void limit(int resource, rlim_t value) {
  rlimit wanted{value, value};
  // macOS does not enforce RLIMIT_AS and refuses to set it; Linux enforces all four. The
  // parent's deadline and kill depend on none of them.
  (void)setrlimit(resource, &wanted);
}

bool confine(long cpu_seconds, long memory_mb) {
  umask(077);
  limit(RLIMIT_CORE, 0);  // a crash must not leave a dump of someone's pages on disk
  limit(RLIMIT_NOFILE, 64);
  limit(RLIMIT_CPU, static_cast<rlim_t>(cpu_seconds));
  limit(RLIMIT_AS, static_cast<rlim_t>(memory_mb) * 1024 * 1024);
  return true;
}
#endif

long option(const std::string& value) {
  char* end = nullptr;
  const long out = std::strtol(value.c_str(), &end, 10);
  if (value.empty() || *end != '\0' || out < 0 || out > 1'000'000) std::_Exit(2);
  return out;
}

// One request line, or false at the end of input or at a line too long to be a request.
bool read_line(std::string& line) {
  static std::string pending;
  for (;;) {
    const size_t at = pending.find('\n');
    if (at != std::string::npos) {
      line = pending.substr(0, at);
      pending.erase(0, at + 1);
      return true;
    }
    if (pending.size() > kMaxRequestLine) return false;
    char chunk[4096];
    const auto n = ::read(0, chunk, sizeof chunk);
    if (n < 0 && errno == EINTR) continue;
    if (n <= 0) return false;
    pending.append(chunk, static_cast<size_t>(n));
  }
}

}  // namespace

int main(int argc, char** argv) {
  long cpu_seconds = 120, memory_mb = 2048;
  for (int i = 1; i + 1 < argc; i += 2) {
    const std::string name = argv[i];
    if (name == "--cpu-seconds") cpu_seconds = option(argv[i + 1]);
    else if (name == "--memory-mb") memory_mb = option(argv[i + 1]);
    else return 2;
  }

  if (!confine(cpu_seconds, memory_mb)) return 2;
  out_fd = dup(1);  // after confine: the copy keeps the binary mode set there
  const int quiet = open(kNull, O_RDWR);
  if (out_fd < 0 || quiet < 0) return 2;
  dup2(quiet, 1);
  dup2(quiet, 2);

  FPDF_LIBRARY_CONFIG config{};
  config.version = 2;
  FPDF_InitLibraryWithConfig(&config);

  {
    Document document;
    std::string line;
    while (read_line(line)) {
      try {
        const json request = json::parse(line);
        const std::string op = request.at("op").get<std::string>();
        if (op == "close") break;
        if (op == "open") {
          const int pages = open_document(document, request.at("path").get<std::string>());
          reply({{"pages", pages}});
        } else if (!document.raw) {
          refuse("failed");
        } else {
          const int index = request.at("index").get<int>();
          if (op == "info") info(document, index);
          else if (op == "native") native(document, index);
          else if (op == "render")
            render(document, index, request.at("dpi").get<int>(), request.at("white_out"),
                   request.at("max_pixels").get<double>());
          else refuse("failed");
        }
      } catch (const Failure& failure) {
        refuse(failure.code);
      } catch (const std::exception&) {  // a bad request, or no memory: the kind is all that is said
        refuse("failed");
      }
    }
  }
  FPDF_DestroyLibrary();
  return 0;
}
