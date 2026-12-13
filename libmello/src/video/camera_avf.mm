// The camera on macOS: an AVCaptureSession with one video data output.
//
// The session gives each frame as a CVPixelBuffer (NV12). The delegate copies
// it into a CameraFrame, so a frame has no tie to the session and the rest of
// the library reads it as it reads a frame of any other camera.
//
// Permission: `start` never makes macOS show its camera question. It fails
// when the user has not allowed the camera. The question is asked by
// `platform_request_camera_permission` alone (mello_camera_request_permission
// in the C API), which the client calls from a button.
//
// Threads:
//  - `start` and `stop` run on the owner's control thread, one at a time.
//    Both wait for the session with a bound.
//  - The session runs on its own serial queue. The delegate gets each frame
//    on a second serial queue and calls the frame callback there.

#include "camera_source.hpp"

#include "../util/log.hpp"

#import <AVFoundation/AVFoundation.h>
#import <CoreMedia/CoreMedia.h>
#import <CoreVideo/CoreVideo.h>

#include <algorithm>
#include <chrono>
#include <cstring>

namespace {

constexpr const char* TAG = "video/camera";

// How long `start` waits for the session to run, and `stop` for it to end.
constexpr int64_t kStartWaitMs = 8000;
constexpr int64_t kStopWaitMs = 3000;

uint64_t steady_us() {
    return static_cast<uint64_t>(std::chrono::duration_cast<std::chrono::microseconds>(
                                     std::chrono::steady_clock::now().time_since_epoch())
                                     .count());
}

// What the delegate and the source share. The delegate can outlive the
// source for a moment (a frame in flight); it then finds no callback.
struct AvfShared {
    std::mutex mutex;
    mello::video::CameraSource::FrameCallback on_frame;  // under mutex
    mello::video::CameraFramePool pool;
    uint64_t serial = 0;  // delegate queue only
    std::atomic<bool> failed{false};
    std::atomic<uint64_t> frames{0};
    bool logged_format = false;  // delegate queue only
};

// One NV12 picture scaled down by a whole `factor`, each output sample the
// mean of a factor x factor block. For a camera that gives only large frames.
void downscale_nv12(const uint8_t* y, size_t y_stride, const uint8_t* uv, size_t uv_stride, uint32_t factor,
                    uint32_t out_w, uint32_t out_h, uint8_t* dst) {
    const uint32_t area = factor * factor;
    for (uint32_t oy = 0; oy < out_h; ++oy) {
        uint8_t* out = dst + static_cast<size_t>(oy) * out_w;
        for (uint32_t ox = 0; ox < out_w; ++ox) {
            uint32_t sum = 0;
            for (uint32_t dy = 0; dy < factor; ++dy) {
                const uint8_t* row = y + static_cast<size_t>(oy * factor + dy) * y_stride + ox * factor;
                for (uint32_t dx = 0; dx < factor; ++dx) sum += row[dx];
            }
            out[ox] = static_cast<uint8_t>((sum + area / 2) / area);
        }
    }
    uint8_t* dst_uv = dst + static_cast<size_t>(out_w) * out_h;
    for (uint32_t oy = 0; oy < out_h / 2; ++oy) {
        uint8_t* out = dst_uv + static_cast<size_t>(oy) * out_w;
        for (uint32_t ox = 0; ox < out_w / 2; ++ox) {
            uint32_t u = 0, v = 0;
            for (uint32_t dy = 0; dy < factor; ++dy) {
                const uint8_t* row = uv + static_cast<size_t>(oy * factor + dy) * uv_stride + ox * factor * 2;
                for (uint32_t dx = 0; dx < factor; ++dx) {
                    u += row[dx * 2];
                    v += row[dx * 2 + 1];
                }
            }
            out[ox * 2] = static_cast<uint8_t>((u + area / 2) / area);
            out[ox * 2 + 1] = static_cast<uint8_t>((v + area / 2) / area);
        }
    }
}

// The cameras a user can choose: the built-in one and the external ones (a
// USB camera, an iPhone as a camera). The built-in camera comes first.
NSArray<AVCaptureDevice*>* list_devices() {
    AVCaptureDeviceDiscoverySession* session = [AVCaptureDeviceDiscoverySession
        discoverySessionWithDeviceTypes:@[ AVCaptureDeviceTypeBuiltInWideAngleCamera, AVCaptureDeviceTypeExternal ]
                              mediaType:AVMediaTypeVideo
                               position:AVCaptureDevicePositionUnspecified];
    NSMutableArray<AVCaptureDevice*>* out = [NSMutableArray array];
    for (AVCaptureDevice* device in session.devices) {
        if (device.deviceType == AVCaptureDeviceTypeBuiltInWideAngleCamera) [out addObject:device];
    }
    for (AVCaptureDevice* device in session.devices) {
        if (device.deviceType != AVCaptureDeviceTypeBuiltInWideAngleCamera) [out addObject:device];
    }
    return out;
}

// The format of `device` to capture in: the smallest one with at least
// `kCameraHeight` lines that runs at `kCameraFps`, 16:9 before the others.
// Null when the device has no such format (the session then keeps its own).
AVCaptureDeviceFormat* choose_format(AVCaptureDevice* device) {
    AVCaptureDeviceFormat* best = nil;
    int64_t best_score = INT64_MAX;
    for (AVCaptureDeviceFormat* format in device.formats) {
        const CMVideoDimensions dim = CMVideoFormatDescriptionGetDimensions(format.formatDescription);
        if (dim.width <= 0 || dim.height < static_cast<int32_t>(mello::video::kCameraHeight)) continue;
        bool rate_ok = false;
        for (AVFrameRateRange* range in format.videoSupportedFrameRateRanges) {
            if (range.minFrameRate <= mello::video::kCameraFps + 0.01 &&
                range.maxFrameRate >= mello::video::kCameraFps - 0.01) {
                rate_ok = true;
            }
        }
        if (!rate_ok) continue;
        const bool wide = std::abs(dim.width * 9 - dim.height * 16) <= dim.height;
        const FourCharCode sub = CMFormatDescriptionGetMediaSubType(format.formatDescription);
        const bool nv12 = sub == kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange ||
                          sub == kCVPixelFormatType_420YpCbCr8BiPlanarFullRange;
        // Lines first, then the shape, then a format that needs no convert.
        const int64_t score = static_cast<int64_t>(dim.height) * 4 + (wide ? 0 : 2) + (nv12 ? 0 : 1);
        if (score < best_score) {
            best_score = score;
            best = format;
        }
    }
    return best;
}

}  // namespace

@interface MelloCameraDelegate : NSObject <AVCaptureVideoDataOutputSampleBufferDelegate>
- (instancetype)initWithShared:(std::shared_ptr<AvfShared>)shared;
@end

@implementation MelloCameraDelegate {
    std::shared_ptr<AvfShared> _shared;
}

- (instancetype)initWithShared:(std::shared_ptr<AvfShared>)shared {
    self = [super init];
    if (self) _shared = std::move(shared);
    return self;
}

- (void)captureOutput:(AVCaptureOutput*)output
    didOutputSampleBuffer:(CMSampleBufferRef)sample
           fromConnection:(AVCaptureConnection*)connection {
    (void)output;
    (void)connection;
    CVPixelBufferRef pixels = CMSampleBufferGetImageBuffer(sample);
    if (!pixels) return;
    const OSType type = CVPixelBufferGetPixelFormatType(pixels);
    const bool full = type == kCVPixelFormatType_420YpCbCr8BiPlanarFullRange;
    if (!full && type != kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange) return;
    if (CVPixelBufferLockBaseAddress(pixels, kCVPixelBufferLock_ReadOnly) != kCVReturnSuccess) return;

    const uint32_t src_w = static_cast<uint32_t>(CVPixelBufferGetWidthOfPlane(pixels, 0));
    const uint32_t src_h = static_cast<uint32_t>(CVPixelBufferGetHeightOfPlane(pixels, 0));
    const uint8_t* y = static_cast<const uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(pixels, 0));
    const uint8_t* uv = static_cast<const uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(pixels, 1));
    const size_t y_stride = CVPixelBufferGetBytesPerRowOfPlane(pixels, 0);
    const size_t uv_stride = CVPixelBufferGetBytesPerRowOfPlane(pixels, 1);

    std::shared_ptr<mello::video::CameraFrame> frame;
    if (y && uv && src_w >= 2 && src_h >= 2) {
        // A frame of twice the lines we ask for, or more, is scaled down.
        const uint32_t factor = std::max<uint32_t>(1, src_h / mello::video::kCameraHeight);
        const uint32_t w = (src_w / factor) & ~1u;
        const uint32_t h = (src_h / factor) & ~1u;
        if (w >= 2 && h >= 2) {
            frame = _shared->pool.take(w, h);
            uint8_t* dst = frame->nv12.data();
            if (factor == 1) {
                for (uint32_t row = 0; row < h; ++row) {
                    std::memcpy(dst + static_cast<size_t>(row) * w, y + static_cast<size_t>(row) * y_stride, w);
                }
                uint8_t* dst_uv = dst + static_cast<size_t>(w) * h;
                for (uint32_t row = 0; row < h / 2; ++row) {
                    std::memcpy(dst_uv + static_cast<size_t>(row) * w, uv + static_cast<size_t>(row) * uv_stride,
                                w);
                }
            } else {
                downscale_nv12(y, y_stride, uv, uv_stride, factor, w, h, dst);
            }
        }
    }
    CVPixelBufferUnlockBaseAddress(pixels, kCVPixelBufferLock_ReadOnly);
    if (!frame) return;

    // BT.601 only when the frame says so: HD cameras give BT.709.
    mello::video::CameraMatrix matrix = mello::video::CameraMatrix::Bt709;
    CFTypeRef attached = CVBufferCopyAttachment(pixels, kCVImageBufferYCbCrMatrixKey, nullptr);
    if (attached) {
        if (CFEqual(attached, kCVImageBufferYCbCrMatrix_ITU_R_601_4)) matrix = mello::video::CameraMatrix::Bt601;
        CFRelease(attached);
    }
    frame->capture_us = steady_us();
    frame->serial = ++_shared->serial;
    frame->matrix = matrix;
    frame->full_range = full;
    _shared->frames.fetch_add(1, std::memory_order_relaxed);
    if (!_shared->logged_format) {
        _shared->logged_format = true;
        MELLO_LOG_INFO(TAG, "camera frames: %ux%u from the device, %ux%u kept, %s, %s range", src_w, src_h,
                       frame->width, frame->height, matrix == mello::video::CameraMatrix::Bt601 ? "BT.601" : "BT.709",
                       full ? "full" : "video");
    }
    std::lock_guard<std::mutex> lock(_shared->mutex);
    if (_shared->on_frame) _shared->on_frame(std::move(frame));
}

@end

namespace mello::video {

namespace {

class AvfCamera final : public CameraSource {
public:
    explicit AvfCamera(std::string id) : id_(std::move(id)) {}
    ~AvfCamera() override { stop(); }

    bool start(FrameCallback on_frame) override {
        if (session_) return false;
        @autoreleasepool {
            // Never ask here: a camera that the user did not allow is a
            // camera that cannot open.
            const AVAuthorizationStatus status = [AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeVideo];
            if (status != AVAuthorizationStatusAuthorized) {
                MELLO_LOG_WARN(TAG, "the camera is not allowed for this app (status %d)", static_cast<int>(status));
                return false;
            }

            AVCaptureDevice* device = nil;
            NSArray<AVCaptureDevice*>* devices = list_devices();
            if (id_.empty()) {
                device = devices.firstObject;
            } else {
                NSString* wanted = [NSString stringWithUTF8String:id_.c_str()];
                for (AVCaptureDevice* candidate in devices) {
                    if ([candidate.uniqueID isEqualToString:wanted]) device = candidate;
                }
            }
            if (!device) {
                MELLO_LOG_WARN(TAG, "no camera to open");
                return false;
            }

            NSError* error = nil;
            AVCaptureDeviceInput* input = [AVCaptureDeviceInput deviceInputWithDevice:device error:&error];
            if (!input) {
                MELLO_LOG_WARN(TAG, "the camera did not open: %s",
                               error ? error.localizedDescription.UTF8String : "no input");
                return false;
            }

            AVCaptureSession* session = [[AVCaptureSession alloc] init];
            [session beginConfiguration];
            if (![session canAddInput:input]) {
                [session commitConfiguration];
                MELLO_LOG_WARN(TAG, "the capture session did not take the camera");
                return false;
            }
            [session addInput:input];

            // The device's own format: the smallest that is large enough.
            // The output then scales it to the size the library keeps.
            uint32_t out_w = 0, out_h = 0;
            AVCaptureDeviceFormat* format = choose_format(device);
            if (format && [device lockForConfiguration:&error]) {
                @try {
                    device.activeFormat = format;
                    const CMTime frame = CMTimeMake(1, static_cast<int32_t>(kCameraFps));
                    device.activeVideoMinFrameDuration = frame;
                    device.activeVideoMaxFrameDuration = frame;
                } @catch (NSException* exception) {
                    MELLO_LOG_WARN(TAG, "the camera kept its own format: %s", exception.reason.UTF8String);
                }
                [device unlockForConfiguration];
                const CMVideoDimensions dim = CMVideoFormatDescriptionGetDimensions(format.formatDescription);
                if (dim.height > 0) {
                    out_h = std::min<uint32_t>(kCameraHeight, static_cast<uint32_t>(dim.height)) & ~1u;
                    out_w = static_cast<uint32_t>(static_cast<uint64_t>(dim.width) * out_h / dim.height) & ~1u;
                }
            }

            AVCaptureVideoDataOutput* output = [[AVCaptureVideoDataOutput alloc] init];
            NSMutableDictionary* settings = [NSMutableDictionary dictionary];
            settings[(id)kCVPixelBufferPixelFormatTypeKey] = @(kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange);
            if (out_w >= 2 && out_h >= 2) {
                settings[(id)kCVPixelBufferWidthKey] = @(out_w);
                settings[(id)kCVPixelBufferHeightKey] = @(out_h);
            }
            output.videoSettings = settings;
            output.alwaysDiscardsLateVideoFrames = YES;

            shared_ = std::make_shared<AvfShared>();
            shared_->on_frame = std::move(on_frame);
            delegate_ = [[MelloCameraDelegate alloc] initWithShared:shared_];
            frame_queue_ = dispatch_queue_create("app.m3llo.camera.frames", DISPATCH_QUEUE_SERIAL);
            [output setSampleBufferDelegate:delegate_ queue:frame_queue_];
            if (![session canAddOutput:output]) {
                [session commitConfiguration];
                clear();
                MELLO_LOG_WARN(TAG, "the capture session did not take the frame output");
                return false;
            }
            [session addOutput:output];
            [session commitConfiguration];

            // The session stopped by itself: the camera was unplugged, or
            // another app took it away.
            std::weak_ptr<AvfShared> weak = shared_;
            NSNotificationCenter* center = [NSNotificationCenter defaultCenter];
            error_observer_ = [center addObserverForName:AVCaptureSessionRuntimeErrorNotification
                                                   object:session
                                                    queue:nil
                                               usingBlock:^(NSNotification* note) {
                                                   (void)note;
                                                   if (auto shared = weak.lock()) shared->failed.store(true);
                                               }];
            gone_observer_ = [center addObserverForName:AVCaptureDeviceWasDisconnectedNotification
                                                  object:device
                                                   queue:nil
                                              usingBlock:^(NSNotification* note) {
                                                  (void)note;
                                                  if (auto shared = weak.lock()) shared->failed.store(true);
                                              }];

            // `startRunning` blocks until the device runs. On its own queue,
            // so a device that hangs does not hold the caller.
            session_queue_ = dispatch_queue_create("app.m3llo.camera.session", DISPATCH_QUEUE_SERIAL);
            dispatch_semaphore_t started = dispatch_semaphore_create(0);
            dispatch_async(session_queue_, ^{
                [session startRunning];
                dispatch_semaphore_signal(started);
            });
            const bool in_time =
                dispatch_semaphore_wait(started, dispatch_time(DISPATCH_TIME_NOW, kStartWaitMs * NSEC_PER_MSEC)) == 0;
            session_ = session;
            if (!in_time || !session.isRunning) {
                MELLO_LOG_WARN(TAG, "the camera did not start%s", in_time ? "" : " in time");
                stop();
                return false;
            }
            MELLO_LOG_INFO(TAG, "camera open: %s (%ux%u asked)", device.localizedName.UTF8String, out_w, out_h);
            return true;
        }
    }

    void stop() override {
        @autoreleasepool {
            if (shared_) {
                // No callback after this returns.
                std::lock_guard<std::mutex> lock(shared_->mutex);
                shared_->on_frame = nullptr;
            }
            if (session_) {
                AVCaptureSession* session = session_;
                dispatch_semaphore_t stopped = dispatch_semaphore_create(0);
                dispatch_async(session_queue_, ^{
                    [session stopRunning];
                    dispatch_semaphore_signal(stopped);
                });
                if (dispatch_semaphore_wait(stopped, dispatch_time(DISPATCH_TIME_NOW, kStopWaitMs * NSEC_PER_MSEC)) !=
                    0) {
                    MELLO_LOG_ERROR(TAG, "the camera did not stop in time; its session is left to end");
                }
            }
            if (shared_ && shared_->failed.load()) failed_after_stop_ = true;
            clear();
        }
    }

    bool failed() const override {
        if (shared_) return shared_->failed.load();
        return failed_after_stop_;
    }

    const char* backend_name() const override { return "avfoundation"; }

private:
    void clear() {
        NSNotificationCenter* center = [NSNotificationCenter defaultCenter];
        if (error_observer_) [center removeObserver:error_observer_];
        if (gone_observer_) [center removeObserver:gone_observer_];
        error_observer_ = nil;
        gone_observer_ = nil;
        session_ = nil;
        delegate_ = nil;
        frame_queue_ = nil;
        session_queue_ = nil;
        shared_.reset();
    }

    std::string id_;
    std::shared_ptr<AvfShared> shared_;
    AVCaptureSession* session_ = nil;
    MelloCameraDelegate* delegate_ = nil;
    dispatch_queue_t frame_queue_ = nil;
    dispatch_queue_t session_queue_ = nil;
    id error_observer_ = nil;
    id gone_observer_ = nil;
    bool failed_after_stop_ = false;
};

}  // namespace

std::vector<CameraDevice> enumerate_platform_cameras() {
    std::vector<CameraDevice> out;
    @autoreleasepool {
        for (AVCaptureDevice* device in list_devices()) {
            CameraDevice entry;
            entry.id = device.uniqueID.UTF8String ? device.uniqueID.UTF8String : "";
            entry.name = device.localizedName.UTF8String ? device.localizedName.UTF8String : "";
            if (entry.id.empty()) continue;
            if (entry.name.empty()) entry.name = "Camera";
            out.push_back(std::move(entry));
        }
    }
    return out;
}

std::unique_ptr<CameraSource> create_platform_camera(const std::string& id) {
    return std::make_unique<AvfCamera>(id);
}

CameraPermission platform_camera_permission() {
    switch ([AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeVideo]) {
        case AVAuthorizationStatusAuthorized:
            return CameraPermission::Granted;
        case AVAuthorizationStatusDenied:
        case AVAuthorizationStatusRestricted:
            return CameraPermission::Denied;
        case AVAuthorizationStatusNotDetermined:
        default:
            return CameraPermission::NotDetermined;
    }
}

void platform_request_camera_permission(std::function<void(bool)> done) {
    [AVCaptureDevice requestAccessForMediaType:AVMediaTypeVideo
                             completionHandler:^(BOOL granted) {
                                 if (done) done(granted);
                             }];
}

}  // namespace mello::video
