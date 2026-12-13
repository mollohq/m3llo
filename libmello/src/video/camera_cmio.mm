// The camera on macOS: CoreMediaIO, the layer under AVFoundation.
//
// Why not an AVCaptureSession: since macOS 14 a capture session runs the
// video effects of macOS inside the app that opens a camera (the reactions
// set off by a hand gesture, the portrait blur and the others). No app can
// turn that off, and it holds some 200 MB of the app's memory with the
// built-in camera (measured 2026-12-13: 300 MB against 5 MB here). A CoreMediaIO
// stream gives the frames of the camera as the camera sends them, and none
// of that loads.
//
// The stream's own format is used: the smallest raw format with 540 lines or
// more, at about 30 frames per second. A camera with no raw format that this
// file reads (one that gives only compressed pictures) is left to the
// AVFoundation reader (camera_avf.mm), which converts every format.
//
// Permission: nothing here makes macOS show its camera question. `start`
// fails when the user has not allowed the camera.
//
// Threads:
//  - `start` and `stop` run on the owner's control thread, one at a time.
//    The calls that start and stop the device run on a queue of the source,
//    and the caller waits for them with a bound.
//  - CoreMediaIO calls `queue_altered` on a thread of its own for each
//    frame. It finds the source through a token, so a call that comes after
//    `stop` finds nothing.

#include "camera_source.hpp"

#include "../util/log.hpp"
#include "camera_pixels_mac.hpp"

#import <AVFoundation/AVFoundation.h>
#import <CoreAudio/CoreAudioTypes.h>
#import <CoreMedia/CoreMedia.h>
#import <CoreMediaIO/CMIOHardware.h>
#import <CoreVideo/CoreVideo.h>

#include <algorithm>
#include <chrono>
#include <cmath>
#include <map>
#include <thread>
#include <vector>

namespace mello::video {

namespace {

constexpr const char* TAG = "video/camera";

constexpr int64_t kStartWaitMs = 8000;
constexpr int64_t kStopWaitMs = 3000;

uint64_t steady_us() {
    return static_cast<uint64_t>(std::chrono::duration_cast<std::chrono::microseconds>(
                                     std::chrono::steady_clock::now().time_since_epoch())
                                     .count());
}

template <typename T>
bool get_value(CMIOObjectID object, CMIOObjectPropertySelector selector, T* out) {
    const CMIOObjectPropertyAddress address = {selector, kCMIOObjectPropertyScopeGlobal,
                                               kCMIOObjectPropertyElementMain};
    UInt32 used = 0;
    return CMIOObjectGetPropertyData(object, &address, 0, nullptr, sizeof(T), &used, out) == noErr &&
           used == sizeof(T);
}

template <typename T>
std::vector<T> get_list(CMIOObjectID object, CMIOObjectPropertySelector selector, UInt32 qualifier_size = 0,
                        const void* qualifier = nullptr) {
    const CMIOObjectPropertyAddress address = {selector, kCMIOObjectPropertyScopeGlobal,
                                               kCMIOObjectPropertyElementMain};
    std::vector<T> out;
    UInt32 size = 0;
    if (CMIOObjectGetPropertyDataSize(object, &address, qualifier_size, qualifier, &size) != noErr) return out;
    out.resize(size / sizeof(T));
    if (out.empty()) return out;
    UInt32 used = 0;
    if (CMIOObjectGetPropertyData(object, &address, qualifier_size, qualifier, size, &used, out.data()) != noErr) {
        out.clear();
        return out;
    }
    out.resize(used / sizeof(T));
    return out;
}

// What the frame callback of CoreMediaIO and the source share.
struct CmioShared {
    std::mutex mutex;
    CameraSource::FrameCallback on_frame;  // under mutex
    CMSimpleQueueRef queue = nullptr;      // set before the stream starts, freed by the last holder
    CameraFramePool pool;
    uint64_t serial = 0;         // callback thread only
    uint64_t last_frame_us = 0;  // callback thread only
    bool logged_format = false;  // callback thread only
    std::atomic<bool> failed{false};
    std::atomic<uint64_t> frames{0};

    ~CmioShared() {
        if (queue) {
            // Frames that nobody read.
            while (const void* left = CMSimpleQueueDequeue(queue)) CFRelease(left);
            CFRelease(queue);
        }
    }
};

// The sources that run, by token. The callback gets a token, not a
// pointer: a callback in flight while its source stops finds no entry.
std::mutex g_sources_mutex;
std::map<uintptr_t, std::shared_ptr<CmioShared>> g_sources;
uintptr_t g_next_token = 1;

void queue_altered(CMIOStreamID, void*, void* refcon) {
    std::shared_ptr<CmioShared> shared;
    {
        std::lock_guard<std::mutex> lock(g_sources_mutex);
        const auto it = g_sources.find(reinterpret_cast<uintptr_t>(refcon));
        if (it != g_sources.end()) shared = it->second;
    }
    if (!shared || !shared->queue) return;
    while (const void* item = CMSimpleQueueDequeue(shared->queue)) {
        CMSampleBufferRef sample = static_cast<CMSampleBufferRef>(const_cast<void*>(item));
        const uint64_t now = steady_us();
        // A camera that runs much faster than we asked (60 per second):
        // about `kCameraFps` are kept. The limit is far under the frame
        // time of a 30 per second camera, so its frames all pass, early or
        // late.
        const bool due = now - shared->last_frame_us >= 1'000'000ull / (kCameraFps * 3 / 2);
        CVImageBufferRef pixels = due ? CMSampleBufferGetImageBuffer(sample) : nullptr;
        std::shared_ptr<CameraFrame> frame = pixels ? camera_frame_from_pixels(pixels, shared->pool) : nullptr;
        if (frame) {
            shared->last_frame_us = now;
            frame->capture_us = now;
            frame->serial = ++shared->serial;
            shared->frames.fetch_add(1, std::memory_order_relaxed);
            if (!shared->logged_format) {
                shared->logged_format = true;
                MELLO_LOG_INFO(TAG, "camera frames: %zux%zu from the device, %ux%u kept, %s, %s range",
                               CVPixelBufferGetWidth(pixels), CVPixelBufferGetHeight(pixels), frame->width,
                               frame->height, frame->matrix == CameraMatrix::Bt601 ? "BT.601" : "BT.709",
                               frame->full_range ? "full" : "video");
            }
            std::lock_guard<std::mutex> lock(shared->mutex);
            if (shared->on_frame) shared->on_frame(std::move(frame));
        }
        CFRelease(sample);
    }
}

// The CoreMediaIO device with the unique id `uid` (the id of the camera
// list), 0 when there is none.
CMIODeviceID find_device(const std::string& uid) {
    for (CMIODeviceID device : get_list<CMIODeviceID>(kCMIOObjectSystemObject, kCMIOHardwarePropertyDevices)) {
        CFStringRef device_uid = nullptr;
        if (!get_value(device, kCMIODevicePropertyDeviceUID, &device_uid) || !device_uid) continue;
        const char* text = [(__bridge NSString*)device_uid UTF8String];
        const bool match = text && uid == text;
        CFRelease(device_uid);
        if (match) return device;
    }
    return 0;
}

struct ChosenFormat {
    CMFormatDescriptionRef format = nullptr;  // retained
    double rate = 0.0;
    int32_t width = 0;
    int32_t height = 0;
};

// The frame rate to ask of `format`: `kCameraFps`, or the nearest rate the
// format has. 0 when the format cannot give 24 per second. The ranges come
// from kCMIOStreamPropertyFrameRateRanges (kCMIOStreamPropertyFrameRates is
// not there on the cameras of a Mac). A stream that does not say gets asked
// for `kCameraFps`.
double usable_rate(CMIOStreamID stream, CMFormatDescriptionRef format, double* highest) {
    const std::vector<AudioValueRange> ranges =
        get_list<AudioValueRange>(stream, kCMIOStreamPropertyFrameRateRanges, sizeof(format), &format);
    *highest = static_cast<double>(kCameraFps);
    if (ranges.empty()) return static_cast<double>(kCameraFps);
    double best = 0.0;
    double top = 0.0;
    for (const AudioValueRange& range : ranges) {
        top = std::max(top, range.mMaximum);
        if (range.mMaximum < 23.9) continue;
        const double rate = std::clamp(static_cast<double>(kCameraFps), range.mMinimum, range.mMaximum);
        if (best == 0.0 || std::fabs(rate - kCameraFps) < std::fabs(best - kCameraFps)) best = rate;
    }
    *highest = top;
    return best;
}

// The format of `stream` to capture in: a raw format this library reads,
// at 24 frames per second or more. With 540 lines or more the smallest one
// wins (16:9 first, and a 30 per second format before a faster one); with
// fewer lines everywhere, the largest.
ChosenFormat choose_format(CMIOStreamID stream) {
    ChosenFormat chosen;
    CFArrayRef formats = nullptr;
    if (!get_value(stream, kCMIOStreamPropertyFormatDescriptions, &formats) || !formats) return chosen;
    int64_t best_score = INT64_MAX;
    for (CFIndex i = 0; i < CFArrayGetCount(formats); ++i) {
        CMFormatDescriptionRef format = static_cast<CMFormatDescriptionRef>(CFArrayGetValueAtIndex(formats, i));
        if (CMFormatDescriptionGetMediaType(format) != kCMMediaType_Video) continue;
        const FourCharCode sub = CMFormatDescriptionGetMediaSubType(format);
        const CMVideoDimensions dim = CMVideoFormatDescriptionGetDimensions(format);
        double highest = 0.0;
        const double rate = usable_rate(stream, format, &highest);
        const bool read = camera_pixel_format_is_read(sub);
        MELLO_LOG_DEBUG(TAG, "camera format %dx%d %c%c%c%c, up to %.0f fps%s", dim.width, dim.height,
                        static_cast<char>(sub >> 24), static_cast<char>(sub >> 16), static_cast<char>(sub >> 8),
                        static_cast<char>(sub), highest, read ? "" : ", not read here");
        if (!read || dim.width < 2 || dim.height < 2 || rate == 0.0) continue;
        const bool enough = dim.height >= static_cast<int32_t>(kCameraHeight);
        const bool wide = std::abs(dim.width * 9 - dim.height * 16) <= dim.height;
        const bool nv12 = sub == kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange ||
                          sub == kCVPixelFormatType_420YpCbCr8BiPlanarFullRange;
        const bool fast = highest > kCameraFps + 1.0;
        const int64_t lines = enough ? dim.height : 100'000 - dim.height;
        const int64_t score =
            (enough ? 0 : 10'000'000) + lines * 8 + (wide ? 0 : 4) + (nv12 ? 0 : 2) + (fast ? 1 : 0);
        if (score < best_score) {
            best_score = score;
            chosen.format = format;
            chosen.rate = rate;
            chosen.width = dim.width;
            chosen.height = dim.height;
        }
    }
    if (chosen.format) CFRetain(chosen.format);
    CFRelease(formats);
    return chosen;
}

// The stream of `device` that gives frames, 0 when it has none.
CMIOStreamID input_stream(CMIODeviceID device) {
    for (CMIOStreamID stream : get_list<CMIOStreamID>(device, kCMIODevicePropertyStreams)) {
        UInt32 direction = 0;
        // 1: a stream that gives frames.
        if (get_value(stream, kCMIOStreamPropertyDirection, &direction) && direction == 1) return stream;
    }
    return 0;
}

class CmioCamera final : public CameraSource {
public:
    explicit CmioCamera(std::string id) : id_(std::move(id)) {}
    ~CmioCamera() override { stop(); }

    bool start(FrameCallback on_frame) override {
        if (token_ != 0) return false;
        @autoreleasepool {
            if ([AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeVideo] != AVAuthorizationStatusAuthorized) {
                MELLO_LOG_WARN(TAG, "the camera is not allowed for this app");
                return false;
            }
            device_ = find_device(id_);
            if (device_ == 0) {
                MELLO_LOG_WARN(TAG, "CoreMediaIO has no camera with this id");
                return false;
            }
            stream_ = input_stream(device_);
            if (stream_ == 0) {
                MELLO_LOG_WARN(TAG, "the camera has no stream of frames");
                return false;
            }
            const ChosenFormat chosen = choose_format(stream_);
            if (!chosen.format) {
                MELLO_LOG_INFO(TAG, "the camera has no raw format that CoreMediaIO gives as it is");
                return false;
            }
            CMIOObjectPropertyAddress address = {kCMIOStreamPropertyFormatDescription,
                                                 kCMIOObjectPropertyScopeGlobal, kCMIOObjectPropertyElementMain};
            OSStatus status =
                CMIOObjectSetPropertyData(stream_, &address, 0, nullptr, sizeof(chosen.format), &chosen.format);
            CFRelease(chosen.format);
            if (status != noErr) {
                // Another app holds the camera with another format: its frames
                // are read as they come.
                MELLO_LOG_INFO(TAG, "the camera kept its format (status %d)", static_cast<int>(status));
            }
            address.mSelector = kCMIOStreamPropertyFrameRate;
            Float64 rate = chosen.rate;
            (void)CMIOObjectSetPropertyData(stream_, &address, 0, nullptr, sizeof(rate), &rate);

            auto shared = std::make_shared<CmioShared>();
            shared->on_frame = std::move(on_frame);
            uintptr_t token = 0;
            {
                std::lock_guard<std::mutex> lock(g_sources_mutex);
                token = g_next_token++;
                g_sources[token] = shared;
            }
            status = CMIOStreamCopyBufferQueue(stream_, queue_altered, reinterpret_cast<void*>(token), &shared->queue);
            if (status != noErr || !shared->queue) {
                MELLO_LOG_WARN(TAG, "the camera gave no frame queue (status %d)", static_cast<int>(status));
                forget(token);
                return false;
            }
            token_ = token;
            shared_ = shared;

            // The device went away (unplugged, the phone out of reach).
            std::weak_ptr<CmioShared> weak = shared;
            const CMIODeviceID device = device_;
            alive_block_ = ^(UInt32, const CMIOObjectPropertyAddress*) {
                UInt32 alive = 1;
                if (get_value(device, kCMIODevicePropertyDeviceIsAlive, &alive) && alive == 0) {
                    if (auto s = weak.lock()) s->failed.store(true);
                }
            };
            const CMIOObjectPropertyAddress alive = {kCMIODevicePropertyDeviceIsAlive,
                                                     kCMIOObjectPropertyScopeGlobal, kCMIOObjectPropertyElementMain};
            work_queue_ = dispatch_queue_create("app.m3llo.camera.device", DISPATCH_QUEUE_SERIAL);
            CMIOObjectAddPropertyListenerBlock(device_, &alive, work_queue_, alive_block_);

            // The start can wait for the device (a phone that wakes up). On
            // the queue of the source, so a device that hangs does not hold
            // the caller.
            auto result = std::make_shared<std::atomic<OSStatus>>(-1);
            dispatch_semaphore_t started = dispatch_semaphore_create(0);
            const CMIOStreamID stream = stream_;
            dispatch_async(work_queue_, ^{
                result->store(CMIODeviceStartStream(device, stream));
                dispatch_semaphore_signal(started);
            });
            const bool in_time =
                dispatch_semaphore_wait(started, dispatch_time(DISPATCH_TIME_NOW, kStartWaitMs * NSEC_PER_MSEC)) == 0;
            if (!in_time || result->load() != noErr) {
                MELLO_LOG_WARN(TAG, "the camera did not start (%s, status %d)", in_time ? "refused" : "not in time",
                               static_cast<int>(result->load()));
                stop();
                return false;
            }
            // A started stream is no proof of frames: a format that could not
            // be set can give pictures this file does not read. The first
            // frame is the proof (a phone needs a moment to wake up).
            const auto deadline = std::chrono::steady_clock::now() + std::chrono::milliseconds(kStartWaitMs);
            while (shared->frames.load(std::memory_order_relaxed) == 0 &&
                   std::chrono::steady_clock::now() < deadline) {
                std::this_thread::sleep_for(std::chrono::milliseconds(20));
            }
            if (shared->frames.load(std::memory_order_relaxed) == 0) {
                MELLO_LOG_WARN(TAG, "the camera started and gave no frame that is read here");
                stop();
                return false;
            }
            MELLO_LOG_INFO(TAG, "camera open: CoreMediaIO, %dx%d at %.0f fps", chosen.width, chosen.height,
                           chosen.rate);
            return true;
        }
    }

    void stop() override {
        if (token_ == 0) return;
        @autoreleasepool {
            if (shared_) {
                // No callback after this returns.
                std::lock_guard<std::mutex> lock(shared_->mutex);
                shared_->on_frame = nullptr;
            }
            const CMIODeviceID device = device_;
            const CMIOStreamID stream = stream_;
            dispatch_semaphore_t stopped = dispatch_semaphore_create(0);
            dispatch_async(work_queue_, ^{
                CMIODeviceStopStream(device, stream);
                // No frame callback from the stream any more.
                CMSimpleQueueRef unused = nullptr;
                CMIOStreamCopyBufferQueue(stream, nullptr, nullptr, &unused);
                if (unused) CFRelease(unused);
                dispatch_semaphore_signal(stopped);
            });
            if (dispatch_semaphore_wait(stopped, dispatch_time(DISPATCH_TIME_NOW, kStopWaitMs * NSEC_PER_MSEC)) != 0) {
                MELLO_LOG_ERROR(TAG, "the camera did not stop in time; its stream is left to end");
            }
            const CMIOObjectPropertyAddress alive = {kCMIODevicePropertyDeviceIsAlive,
                                                     kCMIOObjectPropertyScopeGlobal, kCMIOObjectPropertyElementMain};
            if (alive_block_) CMIOObjectRemovePropertyListenerBlock(device_, &alive, work_queue_, alive_block_);
            alive_block_ = nil;
            if (shared_ && shared_->failed.load()) failed_after_stop_ = true;
            forget(token_);
            token_ = 0;
            shared_.reset();
            work_queue_ = nil;
        }
    }

    bool failed() const override {
        if (shared_) return shared_->failed.load();
        return failed_after_stop_;
    }

    const char* backend_name() const override { return "coremediaio"; }

private:
    static void forget(uintptr_t token) {
        std::lock_guard<std::mutex> lock(g_sources_mutex);
        g_sources.erase(token);
    }

    std::string id_;
    CMIODeviceID device_ = 0;
    CMIOStreamID stream_ = 0;
    uintptr_t token_ = 0;
    std::shared_ptr<CmioShared> shared_;
    dispatch_queue_t work_queue_ = nil;
    CMIOObjectPropertyListenerBlock alive_block_ = nil;
    bool failed_after_stop_ = false;
};

}  // namespace

std::unique_ptr<CameraSource> create_cmio_camera(const std::string& id) {
    return std::make_unique<CmioCamera>(id);
}

bool cmio_camera_format(const std::string& id, CameraFormatChoice* out) {
    @autoreleasepool {
        const CMIODeviceID device = find_device(id);
        const CMIOStreamID stream = device ? input_stream(device) : 0;
        if (stream == 0) return false;
        const ChosenFormat chosen = choose_format(stream);
        if (!chosen.format) return false;
        CFRelease(chosen.format);
        if (out) *out = {chosen.width, chosen.height, chosen.rate};
        return true;
    }
}

}  // namespace mello::video
