#include "camera_source.hpp"

#include "../util/log.hpp"

#include <algorithm>
#include <chrono>
#include <cmath>
#include <condition_variable>
#include <cstdlib>
#include <cstring>
#include <thread>

#ifdef _WIN32
#include <windows.h>
#endif

namespace mello::video {

namespace {

constexpr const char* TAG = "video/camera";

uint64_t steady_us() {
    return static_cast<uint64_t>(std::chrono::duration_cast<std::chrono::microseconds>(
                                     std::chrono::steady_clock::now().time_since_epoch())
                                     .count());
}

// "", "0" and "false" are off. "flat" is the pattern with no face; any
// other value is the pattern with the face.
enum class TestCamera { Off, Flat, Face };

TestCamera test_camera_from_env() {
#ifdef _WIN32
    // The process environment, not the C runtime's copy of it: a value the
    // client sets after its start is in the first only.
    char buffer[16] = {};
    const DWORD n = GetEnvironmentVariableA("MELLO_TEST_CAMERA", buffer, sizeof(buffer));
    if (n == 0 || n >= sizeof(buffer)) return TestCamera::Off;
    const std::string v(buffer);
#else
    const char* value = std::getenv("MELLO_TEST_CAMERA");
    if (!value || !*value) return TestCamera::Off;
    const std::string v(value);
#endif
    if (v == "0" || v == "false") return TestCamera::Off;
    if (v == "flat") return TestCamera::Flat;
    return TestCamera::Face;
}

}  // namespace

// The cameras of the OS (camera_mf.cpp on Windows, camera_avf.mm on macOS).
#if defined(_WIN32) || (defined(__APPLE__) && !defined(MELLO_IOS))
std::vector<CameraDevice> enumerate_platform_cameras();
std::unique_ptr<CameraSource> create_platform_camera(const std::string& id);
#else
static std::vector<CameraDevice> enumerate_platform_cameras() { return {}; }
static std::unique_ptr<CameraSource> create_platform_camera(const std::string&) { return nullptr; }
#endif

// The camera question of the OS (camera_avf.mm on macOS).
#if defined(__APPLE__) && !defined(MELLO_IOS)
CameraPermission platform_camera_permission();
void platform_request_camera_permission(std::function<void(bool)> done);
#else
static CameraPermission platform_camera_permission() { return CameraPermission::Granted; }
static void platform_request_camera_permission(std::function<void(bool)> done) {
    if (done) done(true);
}
#endif

CameraPermission camera_permission() {
    if (test_camera_from_env() != TestCamera::Off) return CameraPermission::Granted;
    return platform_camera_permission();
}

void request_camera_permission(std::function<void(bool)> done) {
    if (test_camera_from_env() != TestCamera::Off) {
        if (done) done(true);
        return;
    }
    platform_request_camera_permission(std::move(done));
}

std::shared_ptr<CameraFrame> CameraFramePool::take(uint32_t width, uint32_t height) {
    std::unique_ptr<CameraFrame> frame;
    {
        std::lock_guard<std::mutex> lock(shared_->mutex);
        if (!shared_->free.empty()) {
            frame = std::move(shared_->free.back());
            shared_->free.pop_back();
        }
    }
    if (!frame) frame = std::make_unique<CameraFrame>();
    const size_t bytes = static_cast<size_t>(width) * height * 3 / 2;
    if (frame->nv12.size() != bytes) frame->nv12.assign(bytes, 0);
    frame->width = width;
    frame->height = height;
    frame->has_test_face = false;

    // The frame goes back to the pool with its buffer when the last holder
    // lets go. A pool that is gone by then frees it.
    std::weak_ptr<Shared> weak = shared_;
    return std::shared_ptr<CameraFrame>(frame.release(), [weak](CameraFrame* f) {
        std::unique_ptr<CameraFrame> owned(f);
        if (auto shared = weak.lock()) {
            std::lock_guard<std::mutex> lock(shared->mutex);
            if (shared->free.size() < kKeep) shared->free.push_back(std::move(owned));
        }
    });
}

std::vector<CameraDevice> enumerate_cameras() {
    if (test_camera_from_env() != TestCamera::Off) {
        return {{kTestCameraId, "Test camera"}};
    }
    return enumerate_platform_cameras();
}

std::unique_ptr<CameraSource> create_camera_source(const std::string& id) {
    const TestCamera test = test_camera_from_env();
    if (test != TestCamera::Off || id == kTestCameraId) {
        return std::make_unique<TestPatternCamera>(kCameraWidth, kCameraHeight, kCameraFps,
                                                   test != TestCamera::Flat);
    }
    return create_platform_camera(id);
}

// ── The test pattern ─────────────────────────────────────────────────────

namespace {

// The path of the face: time in seconds, the middle as a fraction of the
// width, the face height as a fraction of the picture height. Sit, lean
// left, lean right, lean in, back.
struct FaceKey {
    double t;
    double cx;
    double height;
};
constexpr FaceKey kFacePath[] = {
    {0.0, 0.50, 0.30}, {3.0, 0.50, 0.30},  {4.2, 0.30, 0.30},  {7.2, 0.30, 0.30}, {8.4, 0.68, 0.33},
    {11.4, 0.68, 0.33}, {12.6, 0.52, 0.47}, {15.6, 0.52, 0.47}, {17.0, 0.50, 0.30},
};
constexpr double kFaceLoopSeconds = 17.0;
constexpr double kFaceCy = 0.46;
// The drawn face is 0.76 times as wide as high.
constexpr double kFaceWidthPerHeight = 0.762;

}  // namespace

FaceBox test_camera_face(uint64_t n, uint32_t fps) {
    const double t = std::fmod(static_cast<double>(n) / (fps == 0 ? 30 : fps), kFaceLoopSeconds);
    size_t i = 0;
    const size_t last = sizeof(kFacePath) / sizeof(kFacePath[0]) - 1;
    while (i + 1 < last && t >= kFacePath[i + 1].t) ++i;
    const FaceKey& a = kFacePath[i];
    const FaceKey& b = kFacePath[i + 1];
    double u = std::clamp((t - a.t) / (b.t - a.t), 0.0, 1.0);
    u = u * u * (3.0 - 2.0 * u);
    const double cx = a.cx + (b.cx - a.cx) * u;
    const double h = a.height + (b.height - a.height) * u;
    // The width as a fraction of a 16:9 picture's width.
    const double w = h * kFaceWidthPerHeight * 9.0 / 16.0;
    FaceBox box{};
    box.x = static_cast<float>(cx - w * 0.5);
    box.y = static_cast<float>(kFaceCy - h * 0.5);
    box.width = static_cast<float>(w);
    box.height = static_cast<float>(h);
    return box;
}

void fill_test_camera_frame(CameraFrame& frame, uint64_t n, uint32_t fps, bool with_face) {
    const uint32_t w = frame.width;
    const uint32_t h = frame.height;
    if (w == 0 || h == 0 || frame.nv12.size() != static_cast<size_t>(w) * h * 3 / 2) return;
    uint8_t* y_plane = frame.nv12.data();
    uint8_t* uv_plane = y_plane + static_cast<size_t>(w) * h;

    // The middle square, flat. The bands beside it, dark grey.
    const uint32_t square_x0 = w > h ? ((w - h) / 2) & ~1u : 0;
    const uint32_t square_x1 = w > h ? square_x0 + h : w;
    for (uint32_t y = 0; y < h; ++y) {
        uint8_t* row = y_plane + static_cast<size_t>(y) * w;
        std::memset(row, 60, w);
        std::memset(row + square_x0, kTestCameraY, square_x1 - square_x0);
    }
    for (uint32_t y = 0; y < h / 2; ++y) {
        uint8_t* row = uv_plane + static_cast<size_t>(y) * w;
        std::memset(row, 128, w);
        for (uint32_t x = square_x0 & ~1u; x + 1 < square_x1; x += 2) {
            row[x] = kTestCameraCb;
            row[x + 1] = kTestCameraCr;
        }
    }

    // A bright bar that goes down the left band, one pass in two seconds:
    // every frame differs from the one before, as a real camera's does.
    if (square_x0 >= 8) {
        const uint32_t period = (fps == 0 ? 30 : fps) * 2;
        const uint32_t bar_h = std::max<uint32_t>(h / 20, 2);
        const uint32_t bar_y = static_cast<uint32_t>((n % period) * (h - bar_h) / period);
        for (uint32_t y = bar_y; y < bar_y + bar_h; ++y) {
            std::memset(y_plane + static_cast<size_t>(y) * w + 2, 220, square_x0 - 4);
        }
    }

    frame.matrix = CameraMatrix::Bt709;
    frame.full_range = false;
    frame.has_test_face = false;
    if (!with_face) return;

    // The face: a head with hair, eyebrows, eyes, a nose and a mouth, on a
    // neck and shoulders. It is drawn so that the face detector of Windows
    // finds it (measured: every frame of the path), with a box close to
    // `test_face`. The luma carries the face; the chroma is a skin tone.
    const FaceBox box = test_camera_face(n, fps);
    frame.has_test_face = true;
    frame.test_face = box;
    const double cx = (box.x + box.width * 0.5) * w;
    const double cy = (box.y + box.height * 0.5) * h;
    const double rx = box.width * w * 0.5;
    const double ry = box.height * h * 0.5;
    const auto put = [&](int x, int y, double luma, bool skin) {
        y_plane[static_cast<size_t>(y) * w + x] = static_cast<uint8_t>(std::clamp(luma, 0.0, 255.0));
        uint8_t* uv = uv_plane + static_cast<size_t>(y / 2) * w + (x & ~1);
        uv[0] = skin ? 110 : 128;
        uv[1] = skin ? 152 : 128;
    };
    const int w_i = static_cast<int>(w);
    const int h_i = static_cast<int>(h);
    // Shoulders, from under the chin to the bottom of the picture.
    {
        const int x0 = std::max(0, static_cast<int>(cx - 2.2 * rx));
        const int x1 = std::min(w_i - 1, static_cast<int>(cx + 2.2 * rx));
        for (int y = std::max(0, static_cast<int>(cy + 0.95 * ry)); y < h_i; ++y) {
            for (int x = x0; x <= x1; ++x) put(x, y, 55, false);
        }
    }
    // The head: hair, neck and face.
    const int x0 = std::max(0, static_cast<int>(cx - 1.15 * rx));
    const int x1 = std::min(w_i - 1, static_cast<int>(cx + 1.15 * rx));
    const int y0 = std::max(0, static_cast<int>(cy - 1.15 * ry));
    const int y1 = std::min(h_i - 1, static_cast<int>(cy + 1.3 * ry));
    for (int y = y0; y <= y1; ++y) {
        for (int x = x0; x <= x1; ++x) {
            const double nx = (x - cx) / rx;
            const double ny = (y - cy) / ry;
            const double e = nx * nx + ny * ny;
            if (e >= 1.0) {
                if (e < 1.25 && ny < -0.35) {
                    put(x, y, 35, false);  // hair
                } else if (ny > 0.8 && std::fabs(nx) < 0.45) {
                    put(x, y, 150, true);  // neck
                }
                continue;
            }
            // Skin, a little darker to the sides and to the chin.
            double v = 185.0 - 25.0 * std::fabs(nx) - 10.0 * std::max(ny, 0.0);
            if (ny < -0.62) v = 35.0;  // the hair line
            const double ex = std::fabs(nx) - 0.42;
            if (std::fabs(ny + 0.32) < 0.05 && std::fabs(ex) < 0.24) v = 60.0;  // eyebrows
            const double eye = (ex * ex) / (0.19 * 0.19) + ((ny + 0.16) * (ny + 0.16)) / (0.085 * 0.085);
            if (eye < 1.0) {
                v = 45.0;
            } else if (eye < 2.2) {
                v -= 30.0;  // the shadow round an eye
            }
            if (std::fabs(nx) < 0.07 && ny > -0.15 && ny < 0.28) v += 18.0;  // the nose
            if (std::fabs(std::fabs(nx) - 0.11) < 0.05 && std::fabs(ny - 0.33) < 0.035) v = 80.0;
            const double mouth = (nx * nx) / (0.36 * 0.36) + ((ny - 0.58) * (ny - 0.58)) / (0.055 * 0.055);
            if (mouth < 1.0) v = 70.0;
            put(x, y, v, true);
        }
    }
}

struct TestPatternCamera::Impl {
    uint32_t width = 0;
    uint32_t height = 0;
    uint32_t fps = 30;
    bool with_face = true;

    CameraFramePool pool;
    std::thread thread;
    std::mutex mutex;
    std::condition_variable cv;
    bool running = false;
    FrameCallback on_frame;

    void run() {
        const uint64_t start = steady_us();
        uint64_t n = 0;
        while (true) {
            const uint64_t due = start + n * 1'000'000ULL / fps;
            {
                std::unique_lock<std::mutex> lock(mutex);
                const auto wait = std::chrono::microseconds(due > steady_us() ? due - steady_us() : 0);
                if (cv.wait_for(lock, wait, [this] { return !running; })) return;
            }
            auto frame = pool.take(width, height);
            fill_test_camera_frame(*frame, n, fps, with_face);
            frame->capture_us = due;
            frame->serial = n + 1;
            on_frame(std::move(frame));
            ++n;
            // A thread that was held (a debugger, a suspended process) does
            // not send a burst: it goes on from now.
            const uint64_t now = steady_us();
            const uint64_t next_due = start + n * 1'000'000ULL / fps;
            if (now > next_due + 1'000'000ULL) n = (now - start) * fps / 1'000'000ULL;
        }
    }
};

TestPatternCamera::TestPatternCamera(uint32_t width, uint32_t height, uint32_t fps, bool with_face)
    : impl_(std::make_unique<Impl>()) {
    impl_->width = width & ~1u;
    impl_->height = height & ~1u;
    impl_->fps = fps == 0 ? 30 : fps;
    impl_->with_face = with_face;
}

TestPatternCamera::~TestPatternCamera() {
    stop();
}

bool TestPatternCamera::start(FrameCallback on_frame) {
    if (!on_frame || impl_->width == 0 || impl_->height == 0) return false;
    std::lock_guard<std::mutex> lock(impl_->mutex);
    if (impl_->running) return false;
    impl_->on_frame = std::move(on_frame);
    impl_->running = true;
    impl_->thread = std::thread([impl = impl_.get()] { impl->run(); });
    MELLO_LOG_INFO(TAG, "test camera started: %ux%u at %u fps%s", impl_->width, impl_->height,
                   impl_->fps, impl_->with_face ? ", with the face" : "");
    return true;
}

void TestPatternCamera::stop() {
    {
        std::lock_guard<std::mutex> lock(impl_->mutex);
        if (!impl_->running) return;
        impl_->running = false;
    }
    impl_->cv.notify_all();
    // The thread only fills a buffer and calls the callback: it always ends.
    if (impl_->thread.joinable()) impl_->thread.join();
    impl_->on_frame = nullptr;
}

}  // namespace mello::video
