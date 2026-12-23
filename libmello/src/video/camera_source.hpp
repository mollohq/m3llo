#pragma once
// The camera of the user: one frame type and one source interface for every
// backend (Media Foundation on Windows, AVFoundation on macOS, the test
// pattern everywhere).
//
// A camera frame is NV12 in memory. Each consumer uploads it to its own
// graphics device: the stream host draws it into the stream picture, the
// face tracker reads a small copy, the client shows a preview. So a frame
// has no tie to a device, and a camera outlives the stream that shows it.

#include "camera_layout.hpp"
#include "face_motion.hpp"

#include <atomic>
#include <cstdint>
#include <functional>
#include <memory>
#include <mutex>
#include <string>
#include <vector>

namespace mello::video {

/// One camera picture: NV12, 8 bit, rows with no padding (`width` bytes of
/// Y per row, then `height / 2` rows of interleaved Cb Cr).
struct CameraFrame {
    uint32_t width = 0;   ///< even
    uint32_t height = 0;  ///< even
    std::vector<uint8_t> nv12;
    uint64_t capture_us = 0;  ///< steady clock
    uint64_t serial = 0;      ///< goes up by one per frame of a source
    CameraMatrix matrix = CameraMatrix::Bt709;
    bool full_range = false;
    /// Test pattern only: where the pattern drew its face. The face tracker
    /// of a test camera reads this in place of a detector, so a gate runs
    /// the same motion on every machine.
    bool has_test_face = false;
    FaceBox test_face{};

    float aspect() const {
        return height == 0 ? 1.0f : static_cast<float>(width) / static_cast<float>(height);
    }
};

/// A few frame buffers that a source uses in turn. A frame goes back to the
/// pool when its last holder lets go, so a running camera allocates nothing.
class CameraFramePool {
public:
    /// A frame of `width` x `height` to fill. Never null.
    std::shared_ptr<CameraFrame> take(uint32_t width, uint32_t height);

private:
    struct Shared {
        std::mutex mutex;
        std::vector<std::unique_ptr<CameraFrame>> free;
    };
    // The latest frame and the one being filled.
    static constexpr size_t kKeep = 2;
    std::shared_ptr<Shared> shared_ = std::make_shared<Shared>();
};

struct CameraDevice {
    std::string id;    ///< stable for a device; the setting stores it
    std::string name;  ///< for the user
};

/// The id of the test pattern camera.
constexpr const char* kTestCameraId = "mello-test-camera";

class CameraSource {
public:
    /// One frame, on the source's own thread. The frame is shared: a
    /// consumer keeps it as long as it needs.
    using FrameCallback = std::function<void(std::shared_ptr<const CameraFrame>)>;

    virtual ~CameraSource() = default;

    /// Opens the device and starts the frames. False when the device cannot
    /// be opened (not there, in use, no permission).
    virtual bool start(FrameCallback on_frame) = 0;
    /// Stops the frames and closes the device. After it returns, the
    /// callback is not called again. It never waits without a bound.
    virtual void stop() = 0;
    /// True when the device stopped by itself (unplugged, taken away).
    virtual bool failed() const = 0;
    virtual const char* backend_name() const = 0;
};

/// The cameras of this computer. With `MELLO_TEST_CAMERA` set in the
/// environment the list is the test pattern camera alone, so a gate never
/// opens a real camera.
std::vector<CameraDevice> enumerate_cameras();

/// A source for `id` (empty: the first camera). Null when there is none.
std::unique_ptr<CameraSource> create_camera_source(const std::string& id);

/// Whether the OS lets this program open a camera. macOS asks the user
/// once; Windows and Linux have no such question here.
enum class CameraPermission : uint32_t {
    NotDetermined = 0,  ///< the user was not asked yet
    Granted = 1,
    Denied = 2,
};
/// The answer so far. It shows no question. `Granted` where the OS has no
/// question, and while the test pattern camera stands in for the cameras
/// (`MELLO_TEST_CAMERA`): the test pattern needs no permission.
CameraPermission camera_permission();
/// Makes the OS show its question when the user was not asked yet, and gives
/// the answer to `done` on a thread of the OS. With an answer already there,
/// `done` comes at once. Nothing else in this library makes the question
/// show: a camera that is not allowed does not open.
void request_camera_permission(std::function<void(bool)> done);

/// The test pattern, a pure function of the frame number, so a test knows
/// every sample.
///
/// The picture is 16:9. Its middle square is one flat colour
/// (`kTestCameraY`, `kTestCameraCb`, `kTestCameraCr`), which is what a
/// camera with head following off shows. Left and right of it are darker
/// bands. With `with_face`, a face shape moves over the picture on a fixed
/// path and `frame.test_face` holds its box.
constexpr uint8_t kTestCameraY = 134;   // with Cb and Cr: an orange,
constexpr uint8_t kTestCameraCb = 82;   // about RGB 230, 120, 40
constexpr uint8_t kTestCameraCr = 180;
void fill_test_camera_frame(CameraFrame& frame, uint64_t n, uint32_t fps, bool with_face);
/// The face box of test frame `n`, as `fill_test_camera_frame` draws it.
FaceBox test_camera_face(uint64_t n, uint32_t fps);

/// The size and rate every camera is asked for. 540 lines are enough for
/// the largest camera square of a 1080p stream, and a frame is 0.78 MB
/// (1280x720 is 1.38 MB, and the upload to the GPU costs the same again).
constexpr uint32_t kCameraWidth = 960;
constexpr uint32_t kCameraHeight = 540;
constexpr uint32_t kCameraFps = 30;

/// The test pattern camera: `fill_test_camera_frame` at 30 frames per
/// second on its own thread.
class TestPatternCamera : public CameraSource {
public:
    TestPatternCamera(uint32_t width, uint32_t height, uint32_t fps, bool with_face);
    ~TestPatternCamera() override;

    bool start(FrameCallback on_frame) override;
    void stop() override;
    bool failed() const override { return false; }
    const char* backend_name() const override { return "test-pattern"; }

private:
    struct Impl;
    std::unique_ptr<Impl> impl_;
};

}  // namespace mello::video
