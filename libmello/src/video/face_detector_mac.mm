// The face detector on macOS: the face rectangle request of Apple's Vision
// framework, a part of macOS. No model ships with m3llo.
//
// The detector reads a small copy of the camera frame (FaceDetector::
// kDetectWidth wide) as an NV12 CVPixelBuffer. It gives face boxes and
// nothing else: it does not say whose face it is. The boxes go back to the
// caller and are not kept here.
//
// Threads: made, used and freed on the face tracker's thread.

#include "camera_feed.hpp"

#include "../util/log.hpp"

#import <CoreVideo/CoreVideo.h>
#import <Vision/Vision.h>

#include <algorithm>
#include <cstring>

namespace mello::video {

namespace {

constexpr const char* TAG = "video/camera";

class MacFaceDetector final : public FaceDetector {
public:
    MacFaceDetector() { request_ = [[VNDetectFaceRectanglesRequest alloc] init]; }

    ~MacFaceDetector() override {
        if (buffer_) CVPixelBufferRelease(buffer_);
        request_ = nil;
    }

    bool detect(const CameraFrame& frame, std::vector<FaceBox>& out) override {
        out.clear();
        uint32_t w = 0, h = 0;
        downscale_luma(frame, kDetectWidth, luma_, w, h);
        if (w == 0 || h == 0) return false;
        @autoreleasepool {
            if (!fill(frame, w, h)) return fail("buffer", 0);
            NSDictionary* options = @{};
            VNImageRequestHandler* handler = [[VNImageRequestHandler alloc] initWithCVPixelBuffer:buffer_
                                                                                          options:options];
            NSError* error = nil;
            if (![handler performRequests:@[ request_ ] error:&error]) {
                return fail("detect", error ? static_cast<long>(error.code) : 0);
            }
            for (VNFaceObservation* face in request_.results) {
                // Vision counts from the bottom left, in fractions of the
                // picture. A face box here has its top left first.
                const CGRect box = face.boundingBox;
                FaceBox f{};
                f.x = static_cast<float>(box.origin.x);
                f.y = static_cast<float>(1.0 - box.origin.y - box.size.height);
                f.width = static_cast<float>(box.size.width);
                f.height = static_cast<float>(box.size.height);
                out.push_back(f);
            }
        }
        return true;
    }

private:
    // The small copy as an NV12 buffer: the luma that `downscale_luma` made
    // and the chroma of the nearest camera sample.
    bool fill(const CameraFrame& frame, uint32_t w, uint32_t h) {
        if (buffer_ && (CVPixelBufferGetWidth(buffer_) != w || CVPixelBufferGetHeight(buffer_) != h)) {
            CVPixelBufferRelease(buffer_);
            buffer_ = nullptr;
        }
        if (!buffer_) {
            const OSType format = frame.full_range ? kCVPixelFormatType_420YpCbCr8BiPlanarFullRange
                                                   : kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange;
            if (CVPixelBufferCreate(kCFAllocatorDefault, w, h, format, nullptr, &buffer_) != kCVReturnSuccess) {
                buffer_ = nullptr;
                return false;
            }
        }
        if (CVPixelBufferLockBaseAddress(buffer_, 0) != kCVReturnSuccess) return false;
        uint8_t* y = static_cast<uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(buffer_, 0));
        uint8_t* uv = static_cast<uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(buffer_, 1));
        const size_t y_stride = CVPixelBufferGetBytesPerRowOfPlane(buffer_, 0);
        const size_t uv_stride = CVPixelBufferGetBytesPerRowOfPlane(buffer_, 1);
        const bool ok = y && uv;
        if (ok) {
            for (uint32_t row = 0; row < h; ++row) {
                std::memcpy(y + static_cast<size_t>(row) * y_stride, luma_.data() + static_cast<size_t>(row) * w, w);
            }
            const uint8_t* src_uv = frame.nv12.data() + static_cast<size_t>(frame.width) * frame.height;
            for (uint32_t row = 0; row < h / 2; ++row) {
                uint8_t* dst = uv + static_cast<size_t>(row) * uv_stride;
                const uint32_t sy = std::min(row * frame.height / h, frame.height / 2 - 1);
                const uint8_t* src = src_uv + static_cast<size_t>(sy) * frame.width;
                for (uint32_t col = 0; col < w / 2; ++col) {
                    const uint32_t sx = std::min(col * frame.width / w, frame.width / 2 - 1) * 2;
                    dst[col * 2] = src[sx];
                    dst[col * 2 + 1] = src[sx + 1];
                }
            }
        }
        CVPixelBufferUnlockBaseAddress(buffer_, 0);
        return ok;
    }

    bool fail(const char* stage, long code) {
        if (!failed_logged_) {
            failed_logged_ = true;
            MELLO_LOG_WARN(TAG, "the face detector failed at %s: %ld", stage, code);
        }
        return false;
    }

    VNDetectFaceRectanglesRequest* request_ = nil;
    CVPixelBufferRef buffer_ = nullptr;
    std::vector<uint8_t> luma_;
    bool failed_logged_ = false;
};

}  // namespace

std::unique_ptr<FaceDetector> create_face_detector() {
    @autoreleasepool {
        auto detector = std::make_unique<MacFaceDetector>();
        MELLO_LOG_INFO(TAG, "face detector ready (Vision)");
        return detector;
    }
}

}  // namespace mello::video
