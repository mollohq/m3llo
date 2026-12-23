#pragma once
// The open camera of a context: the source, its latest frame, and the crop
// that head following gives.
//
// One feed serves every consumer. The stream host asks it for the picture
// to draw into each encoded frame, and the client asks it for the preview.
// A consumer never waits for the camera: `view` gives the latest frame that
// is there, or nothing.
//
// Threads:
//  - `open`, `close`, `set_follow_head` run on the owner's control thread,
//    one at a time.
//  - The source's thread gives each frame to `on_frame`.
//  - The face tracker's thread gives each detection to `on_faces`.
//  - `view`, `state`, `frame_serial` are safe on any thread.
// One mutex guards the latest frame and the motion. Nothing waits under it.
//
// The face boxes are kept in memory only, inside the motion. This class
// never stores, logs or sends them.

#include "camera_source.hpp"
#include "face_motion.hpp"

#include <atomic>
#include <memory>
#include <mutex>
#include <string>
#include <thread>
#include <vector>

namespace mello::video {

class FaceTracker;

enum class CameraState : uint32_t {
    Closed = 0,
    /// The device is open and frames come.
    Open = 1,
    /// The device could not be opened, or it stopped by itself. The stream
    /// goes on without the camera.
    Failed = 2,
};

class CameraFeed {
public:
    CameraFeed();
    ~CameraFeed();
    CameraFeed(const CameraFeed&) = delete;
    CameraFeed& operator=(const CameraFeed&) = delete;

    /// Opens the camera `device_id` (empty: the first one). A feed that is
    /// open on another device closes it first. False, and the state
    /// `Failed`, when the device cannot be opened.
    bool open(const std::string& device_id);
    /// Opens a source the caller made. For tests.
    bool open_source(std::unique_ptr<CameraSource> source);
    /// Closes the device. The state is `Closed`, also after a failure.
    void close();

    /// Head following on or off. Off: the crop is the middle of the camera
    /// picture and the detector does not run.
    void set_follow_head(bool follow);
    /// The cost measurement only: the OS detector also reads the frames of
    /// a test camera. Set it before `open`.
    void set_force_detector(bool force) { force_detector_ = force; }
    bool follow_head() const { return follow_head_.load(std::memory_order_relaxed); }

    CameraState state() const;
    /// The serial of the latest frame, 0 when there is none. A consumer
    /// compares it with the frame it drew last.
    uint64_t frame_serial() const { return frame_serial_.load(std::memory_order_acquire); }

    struct View {
        std::shared_ptr<const CameraFrame> frame;
        CameraCrop crop;
    };
    /// The latest frame and the crop for a picture drawn at `now_us`. False
    /// when no frame is there: the camera is closed, it failed, or its last
    /// frame is older than `kStaleUs` (a camera that stopped must not stay
    /// in the stream as a still picture).
    bool view(uint64_t now_us, View& out);

    /// The picture for a preview (`render_camera_preview`) of the latest
    /// frame, when it is newer than `*serial`. False when there is none.
    bool preview(uint32_t side, bool mirror, uint8_t* rgba, uint64_t* serial);

    /// A frame older than this is not shown.
    static constexpr uint64_t kStaleUs = 1'000'000;

    /// The latest frame alone, for the face tracker.
    std::shared_ptr<const CameraFrame> latest_frame() const;
    /// One detection, from the face tracker's thread. `detect_ms` is the
    /// time the detector took.
    void on_faces(const FaceBox* faces, size_t count, uint64_t now_us, double detect_ms = 0.0);
    /// Detections so far and the time of the last one, for the cost
    /// measurement. Counts only, never a box.
    uint64_t detections() const { return detections_.load(std::memory_order_relaxed); }
    double last_detect_ms() const { return last_detect_ms_.load(std::memory_order_relaxed); }

private:
    void on_frame(std::shared_ptr<const CameraFrame> frame);

    std::mutex op_mutex_;  // open, close, set_follow_head
    std::unique_ptr<CameraSource> source_;    // under op_mutex_
    std::unique_ptr<FaceTracker> tracker_;    // under op_mutex_
    bool opened_ = false;                     // under op_mutex_
    bool force_detector_ = false;             // under op_mutex_

    mutable std::mutex mutex_;
    std::shared_ptr<const CameraFrame> latest_;  // under mutex_
    FaceMotion motion_{16.0f / 9.0f};            // under mutex_

    std::atomic<uint64_t> frame_serial_{0};
    std::atomic<uint64_t> detections_{0};
    std::atomic<double> last_detect_ms_{0.0};
    std::atomic<bool> follow_head_{true};
    std::atomic<uint32_t> state_{static_cast<uint32_t>(CameraState::Closed)};
};

/// The face detector of the OS. Made, used and freed on the face tracker's
/// thread only (the Windows one lives in a WinRT apartment of that thread).
class FaceDetector {
public:
    virtual ~FaceDetector() = default;
    /// The faces of `frame`. False when the detector failed; `out` is then
    /// empty. The detector reads a small copy of the frame
    /// (`kDetectWidth` wide), never the frame at its full size.
    virtual bool detect(const CameraFrame& frame, std::vector<FaceBox>& out) = 0;

    /// The width of the copy the detector reads.
    static constexpr uint32_t kDetectWidth = 320;
};

/// The detector of this OS, or null when it has none (head following then
/// keeps the middle of the picture). Windows: face_detector_win.cpp. macOS:
/// face_detector_mac.mm.
std::unique_ptr<FaceDetector> create_face_detector();

/// The face tracker: its own thread, `kRateHz` times per second the feed's
/// latest frame through the detector, the boxes to `CameraFeed::on_faces`.
/// A test camera frame carries its own face box; that box is used and no
/// detector runs, so a gate gives the same motion on every machine.
class FaceTracker {
public:
    /// Starts the thread. `force_detector`: the OS detector also reads a
    /// test camera frame (the cost measurement).
    FaceTracker(CameraFeed* feed, bool force_detector);
    /// Stops the thread. It never waits without a bound: a detector that
    /// hangs keeps its thread, and the thread no longer touches the feed.
    ~FaceTracker();
    void stop();

    /// Detections per second.
    static constexpr uint32_t kRateHz = 2;

private:
    struct Shared;
    std::shared_ptr<Shared> shared_;
    std::thread thread_;
};

/// The square `crop` of `frame` as `side` x `side` RGBA with straight alpha:
/// the camera's colours as RGB, the four corners cut as in the stream
/// (`camera_mask_alpha`), flipped left to right with `mirror`. Pure.
void render_camera_preview(const CameraFrame& frame, const CameraCrop& crop, uint32_t side, bool mirror,
                           uint8_t* rgba);

/// A box-filtered copy of the luma of `frame`, at most `max_width` wide,
/// for a detector. Pure.
void downscale_luma(const CameraFrame& frame, uint32_t max_width, std::vector<uint8_t>& out,
                    uint32_t& out_width, uint32_t& out_height);

}  // namespace mello::video
