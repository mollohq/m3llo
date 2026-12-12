#include "camera_feed.hpp"

#include "../util/log.hpp"

#include <algorithm>
#include <chrono>
#include <condition_variable>

namespace mello::video {

namespace {
constexpr const char* TAG = "video/camera";
}

#ifndef _WIN32
// No face detector on this OS yet: head following keeps the middle.
std::unique_ptr<FaceDetector> create_face_detector() {
    return nullptr;
}
#endif

void downscale_luma(const CameraFrame& frame, uint32_t max_width, std::vector<uint8_t>& out,
                    uint32_t& out_width, uint32_t& out_height) {
    out_width = out_height = 0;
    out.clear();
    if (frame.width == 0 || frame.height == 0 || max_width == 0) return;
    const uint32_t factor = std::max<uint32_t>(1, (frame.width + max_width - 1) / max_width);
    const uint32_t w = (frame.width / factor) & ~1u;
    const uint32_t h = (frame.height / factor) & ~1u;
    if (w == 0 || h == 0) return;
    out.resize(static_cast<size_t>(w) * h);
    const uint8_t* src = frame.nv12.data();
    for (uint32_t y = 0; y < h; ++y) {
        for (uint32_t x = 0; x < w; ++x) {
            uint32_t sum = 0;
            for (uint32_t dy = 0; dy < factor; ++dy) {
                const uint8_t* row = src + static_cast<size_t>(y * factor + dy) * frame.width + x * factor;
                for (uint32_t dx = 0; dx < factor; ++dx) sum += row[dx];
            }
            out[static_cast<size_t>(y) * w + x] = static_cast<uint8_t>(sum / (factor * factor));
        }
    }
    out_width = w;
    out_height = h;
}

// ── The face tracker ─────────────────────────────────────────────────────

struct FaceTracker::Shared {
    std::mutex mutex;
    std::condition_variable cv;
    CameraFeed* feed = nullptr;  // null after stop: the thread lets go
    bool stop = false;
    bool exited = false;
    bool force_detector = false;
};

FaceTracker::FaceTracker(CameraFeed* feed, bool force_detector) : shared_(std::make_shared<Shared>()) {
    shared_->feed = feed;
    shared_->force_detector = force_detector;
    thread_ = std::thread([shared = shared_] {
        std::unique_ptr<FaceDetector> detector;
        bool detector_tried = false;
        std::vector<FaceBox> faces;
        uint64_t last_serial = 0;
        const auto interval = std::chrono::microseconds(1'000'000 / kRateHz);
        auto next = std::chrono::steady_clock::now();
        while (true) {
            std::shared_ptr<const CameraFrame> frame;
            {
                std::unique_lock<std::mutex> lock(shared->mutex);
                if (shared->cv.wait_until(lock, next, [&] { return shared->stop; })) break;
                frame = shared->feed ? shared->feed->latest_frame() : nullptr;
            }
            next += interval;
            // A thread that was held does not run a burst of detections.
            const auto now = std::chrono::steady_clock::now();
            if (next < now) next = now + interval;
            if (!frame || frame->serial == last_serial) continue;
            last_serial = frame->serial;

            faces.clear();
            double detect_ms = 0.0;
            if (frame->has_test_face && !shared->force_detector) {
                faces.push_back(frame->test_face);
            } else {
                if (!detector_tried) {
                    detector_tried = true;
                    detector = create_face_detector();
                }
                if (!detector) continue;
                const auto t0 = std::chrono::steady_clock::now();
                if (!detector->detect(*frame, faces)) faces.clear();
                detect_ms = std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t0)
                                .count();
            }
            const uint64_t now_us = static_cast<uint64_t>(
                std::chrono::duration_cast<std::chrono::microseconds>(
                    std::chrono::steady_clock::now().time_since_epoch())
                    .count());
            std::lock_guard<std::mutex> lock(shared->mutex);
            if (shared->feed) shared->feed->on_faces(faces.data(), faces.size(), now_us, detect_ms);
        }
        detector.reset();
        {
            std::lock_guard<std::mutex> lock(shared->mutex);
            shared->exited = true;
        }
        shared->cv.notify_all();
    });
}

FaceTracker::~FaceTracker() {
    stop();
}

void FaceTracker::stop() {
    if (!thread_.joinable()) return;
    bool exited = false;
    {
        std::unique_lock<std::mutex> lock(shared_->mutex);
        shared_->stop = true;
        shared_->feed = nullptr;
        shared_->cv.notify_all();
        exited = shared_->cv.wait_for(lock, std::chrono::seconds(2), [&] { return shared_->exited; });
    }
    if (exited) {
        thread_.join();
    } else {
        MELLO_LOG_ERROR(TAG, "the face detector did not stop in time; its thread is left to end");
        thread_.detach();
    }
}

CameraFeed::CameraFeed() = default;

CameraFeed::~CameraFeed() {
    close();
}

bool CameraFeed::open(const std::string& device_id) {
    auto source = create_camera_source(device_id);
    if (!source) {
        std::lock_guard<std::mutex> op(op_mutex_);
        MELLO_LOG_WARN(TAG, "no camera to open");
        state_.store(static_cast<uint32_t>(CameraState::Failed), std::memory_order_release);
        return false;
    }
    return open_source(std::move(source));
}

bool CameraFeed::open_source(std::unique_ptr<CameraSource> source) {
    close();
    std::lock_guard<std::mutex> op(op_mutex_);
    if (!source) return false;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        latest_.reset();
        motion_.reset();
    }
    frame_serial_.store(0, std::memory_order_release);
    source_ = std::move(source);
    if (!source_->start([this](std::shared_ptr<const CameraFrame> frame) { on_frame(std::move(frame)); })) {
        MELLO_LOG_WARN(TAG, "the camera did not open (%s)", source_->backend_name());
        source_.reset();
        state_.store(static_cast<uint32_t>(CameraState::Failed), std::memory_order_release);
        return false;
    }
    opened_ = true;
    state_.store(static_cast<uint32_t>(CameraState::Open), std::memory_order_release);
    if (follow_head_.load(std::memory_order_relaxed)) {
        tracker_ = std::make_unique<FaceTracker>(this, force_detector_);
    }
    MELLO_LOG_INFO(TAG, "camera open (%s), head following %s", source_->backend_name(),
                   tracker_ ? "on" : "off");
    return true;
}

void CameraFeed::close() {
    std::lock_guard<std::mutex> op(op_mutex_);
    // The tracker reads the feed: it stops first.
    if (tracker_) {
        tracker_->stop();
        tracker_.reset();
    }
    if (source_) {
        source_->stop();
        source_.reset();
        MELLO_LOG_INFO(TAG, "camera closed");
    }
    opened_ = false;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        latest_.reset();
        motion_.reset();
    }
    frame_serial_.store(0, std::memory_order_release);
    state_.store(static_cast<uint32_t>(CameraState::Closed), std::memory_order_release);
}

void CameraFeed::set_follow_head(bool follow) {
    std::lock_guard<std::mutex> op(op_mutex_);
    if (follow_head_.exchange(follow, std::memory_order_relaxed) == follow) return;
    if (!follow) {
        if (tracker_) {
            tracker_->stop();
            tracker_.reset();
        }
        std::lock_guard<std::mutex> lock(mutex_);
        motion_.reset();
    } else if (opened_ && !tracker_) {
        tracker_ = std::make_unique<FaceTracker>(this, force_detector_);
    }
    MELLO_LOG_INFO(TAG, "head following %s", follow ? "on" : "off");
}

CameraState CameraFeed::state() const {
    return static_cast<CameraState>(state_.load(std::memory_order_acquire));
}

void CameraFeed::on_frame(std::shared_ptr<const CameraFrame> frame) {
    if (!frame) return;
    const uint64_t serial = frame->serial;
    {
        std::lock_guard<std::mutex> lock(mutex_);
        if (!latest_ || latest_->width != frame->width || latest_->height != frame->height) {
            motion_.set_aspect(frame->aspect());
        }
        latest_ = std::move(frame);
    }
    frame_serial_.store(serial, std::memory_order_release);
}

std::shared_ptr<const CameraFrame> CameraFeed::latest_frame() const {
    std::lock_guard<std::mutex> lock(mutex_);
    return latest_;
}

void CameraFeed::on_faces(const FaceBox* faces, size_t count, uint64_t now_us, double detect_ms) {
    detections_.fetch_add(1, std::memory_order_relaxed);
    last_detect_ms_.store(detect_ms, std::memory_order_relaxed);
    if (!follow_head_.load(std::memory_order_relaxed)) return;
    std::lock_guard<std::mutex> lock(mutex_);
    motion_.on_detection(faces, count, now_us);
}

bool CameraFeed::view(uint64_t now_us, View& out) {
    std::lock_guard<std::mutex> lock(mutex_);
    if (!latest_) return false;
    if (now_us > latest_->capture_us && now_us - latest_->capture_us > kStaleUs) {
        // The camera stopped giving frames (unplugged, taken by another
        // app). The stream goes on without it.
        if (state_.load(std::memory_order_relaxed) == static_cast<uint32_t>(CameraState::Open)) {
            state_.store(static_cast<uint32_t>(CameraState::Failed), std::memory_order_release);
            MELLO_LOG_WARN(TAG, "the camera gives no frames; the stream goes on without it");
        }
        return false;
    }
    if (state_.load(std::memory_order_relaxed) == static_cast<uint32_t>(CameraState::Failed)) {
        // The frames came back (the other app let the camera go). A device
        // that never opened has no frame and left above.
        state_.store(static_cast<uint32_t>(CameraState::Open), std::memory_order_release);
        MELLO_LOG_INFO(TAG, "the camera gives frames again");
    }
    out.frame = latest_;
    out.crop = follow_head_.load(std::memory_order_relaxed)
                   ? motion_.advance(now_us)
                   : clamp_camera_crop(CameraCrop{}, latest_->aspect());
    return true;
}

}  // namespace mello::video
