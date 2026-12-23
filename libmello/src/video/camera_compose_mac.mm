#include "camera_compose_mac.hpp"

#include "../util/log.hpp"

#import <Accelerate/Accelerate.h>
#import <CoreFoundation/CoreFoundation.h>
#import <VideoToolbox/VideoToolbox.h>

#include <algorithm>
#include <cmath>
#include <cstring>
#include <vector>

namespace mello::video {

namespace {

constexpr const char* TAG = "video/camera";

// At most this many pictures are alive at once. A moving game needs one, a
// still one two (the last picture and its copy with the camera of now); the
// rest is room for a buffer that the encoder has not let go yet.
constexpr int kPoolLimit = 4;

uint8_t clamp8(float v) {
    return static_cast<uint8_t>(std::clamp(v + 0.5f, 0.0f, 255.0f));
}

}  // namespace

struct MacCameraComposer::Impl {
    VTPixelTransferSessionRef transfer = nullptr;
    CVPixelBufferPoolRef pool = nullptr;
    uint32_t width = 0;
    uint32_t height = 0;

    // The last picture, with or without a camera.
    CVPixelBufferRef last = nullptr;
    bool last_camera = false;

    // The game picture under the camera square of `last`.
    PixelRect patch_rect{};
    std::vector<uint8_t> patch_y;
    std::vector<uint8_t> patch_uv;

    // The camera square as it is drawn: the crop scaled to the square, in
    // the stream's colours. Made again when the frame, the crop or the size
    // changes.
    std::vector<uint8_t> tile_y;
    std::vector<uint8_t> tile_uv;
    uint64_t tile_serial = 0;
    CameraCrop tile_crop{};
    uint32_t tile_side = 0;

    // How much of the camera each sample of the square shows, 0 to 255.
    std::vector<uint8_t> mask_y;
    std::vector<uint8_t> mask_uv;
    uint32_t mask_side = 0;

    bool failed_logged = false;

    ~Impl() { release(); }

    void release() {
        if (last) CVPixelBufferRelease(last);
        last = nullptr;
        last_camera = false;
        if (pool) CVPixelBufferPoolRelease(pool);
        pool = nullptr;
        if (transfer) {
            VTPixelTransferSessionInvalidate(transfer);
            CFRelease(transfer);
        }
        transfer = nullptr;
        width = height = 0;
        patch_y = {};
        patch_uv = {};
        tile_y = {};
        tile_uv = {};
        mask_y = {};
        mask_uv = {};
        tile_serial = 0;
        tile_side = mask_side = 0;
    }

    void fail(const char* what, int code) {
        if (failed_logged) return;
        failed_logged = true;
        MELLO_LOG_WARN(TAG, "the camera draw failed at %s: %d", what, code);
    }

    bool ensure(uint32_t w, uint32_t h) {
        if (pool && transfer && w == width && h == height) return true;
        release();
        OSStatus status = VTPixelTransferSessionCreate(kCFAllocatorDefault, &transfer);
        if (status != noErr || !transfer) {
            transfer = nullptr;
            fail("the scaler", static_cast<int>(status));
            return false;
        }
        // The whole source onto the whole picture, as the encoder scales a
        // source of another size. BT.709 luma and chroma, as the encoder
        // makes of an HD picture. The primaries and the transfer function
        // stay those of the source: the colours are not changed here.
        VTSessionSetProperty(transfer, kVTPixelTransferPropertyKey_ScalingMode, kVTScalingMode_Normal);
        VTSessionSetProperty(transfer, kVTPixelTransferPropertyKey_DestinationYCbCrMatrix,
                             kCVImageBufferYCbCrMatrix_ITU_R_709_2);

        NSDictionary* attributes = @{
            (id)kCVPixelBufferPixelFormatTypeKey : @(kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange),
            (id)kCVPixelBufferWidthKey : @(w),
            (id)kCVPixelBufferHeightKey : @(h),
            (id)kCVPixelBufferIOSurfacePropertiesKey : @{},
        };
        const CVReturn made =
            CVPixelBufferPoolCreate(kCFAllocatorDefault, nullptr, (__bridge CFDictionaryRef)attributes, &pool);
        if (made != kCVReturnSuccess || !pool) {
            pool = nullptr;
            fail("the picture pool", made);
            release();
            return false;
        }
        width = w;
        height = h;
        return true;
    }

    CVPixelBufferRef take() {
        NSDictionary* aux = @{(id)kCVPixelBufferPoolAllocationThresholdKey : @(kPoolLimit)};
        CVPixelBufferRef out = nullptr;
        const CVReturn made = CVPixelBufferPoolCreatePixelBufferWithAuxAttributes(
            kCFAllocatorDefault, pool, (__bridge CFDictionaryRef)aux, &out);
        if (made != kCVReturnSuccess || !out) {
            fail("a picture", made);
            return nullptr;
        }
        return out;
    }

    void keep(CVPixelBufferRef picture, bool camera) {
        CVPixelBufferRetain(picture);
        if (last) CVPixelBufferRelease(last);
        last = picture;
        last_camera = camera;
    }

    void build_mask(uint32_t side) {
        if (mask_side == side) return;
        mask_side = side;
        mask_y.assign(static_cast<size_t>(side) * side, 0);
        const float soft = 1.5f / static_cast<float>(side);
        const float inv = 1.0f / static_cast<float>(side);
        for (uint32_t y = 0; y < side; ++y) {
            for (uint32_t x = 0; x < side; ++x) {
                const float a = camera_mask_alpha((x + 0.5f) * inv, (y + 0.5f) * inv, soft);
                mask_y[static_cast<size_t>(y) * side + x] = static_cast<uint8_t>(a * 255.0f + 0.5f);
            }
        }
        // One chroma sample covers four luma samples: the mean of their masks.
        const uint32_t half = side / 2;
        mask_uv.assign(static_cast<size_t>(half) * half, 0);
        for (uint32_t y = 0; y < half; ++y) {
            for (uint32_t x = 0; x < half; ++x) {
                const uint8_t* r0 = mask_y.data() + static_cast<size_t>(y * 2) * side + x * 2;
                const uint8_t* r1 = r0 + side;
                mask_uv[static_cast<size_t>(y) * half + x] =
                    static_cast<uint8_t>((r0[0] + r0[1] + r1[0] + r1[1] + 2) / 4);
            }
        }
    }

    // The crop of the camera frame, scaled to `side` x `side`, in BT.709
    // studio range.
    bool build_tile(const Camera& camera, uint32_t side) {
        const CameraFrame& frame = *camera.frame;
        if (tile_side == side && tile_serial == frame.serial && tile_crop.cx == camera.crop.cx &&
            tile_crop.cy == camera.crop.cy && tile_crop.side == camera.crop.side) {
            return true;
        }
        if (frame.width < 2 || frame.height < 2) return false;
        const CropUv uv = camera_crop_uv(camera.crop, frame.aspect());
        const float fw = static_cast<float>(frame.width);
        const float fh = static_cast<float>(frame.height);
        const float x0f = uv.u0 * fw;
        const float y0f = uv.v0 * fh;
        const float span = std::max(2.0f, (uv.v1 - uv.v0) * fh);

        const uint8_t* src_y = frame.nv12.data();
        const uint8_t* src_uv = src_y + static_cast<size_t>(frame.width) * frame.height;
        tile_y.resize(static_cast<size_t>(side) * side);
        tile_uv.resize(static_cast<size_t>(side) * (side / 2));

        // Luma: the crop at its exact place, between camera samples too, so
        // a crop that glides moves by less than one sample of the square.
        // vImage counts rows from the bottom of a picture.
        const float scale = static_cast<float>(side) / span;
        vImage_Buffer in_y{const_cast<uint8_t*>(src_y), frame.height, frame.width, frame.width};
        vImage_Buffer out_y{tile_y.data(), side, side, side};
        const vImage_AffineTransform to_tile{scale, 0.0f, 0.0f, scale, -x0f * scale,
                                             static_cast<float>(side) - (fh - y0f) * scale};
        vImage_Error scaled = vImageAffineWarp_Planar8(&in_y, &out_y, nullptr, &to_tile, 0,
                                                       kvImageHighQualityResampling | kvImageEdgeExtend);
        if (scaled != kvImageNoError) {
            fail("the camera scale", static_cast<int>(scaled));
            return false;
        }

        // Chroma: the crop in whole chroma samples. A chroma sample is two
        // luma samples wide, and colour has little detail.
        const uint32_t cw = frame.width / 2;
        const uint32_t ch = frame.height / 2;
        const auto whole = [](float v, uint32_t limit) {
            return static_cast<uint32_t>(std::clamp<long>(std::lround(v), 0, static_cast<long>(limit)));
        };
        const uint32_t cx0 = whole(x0f / 2.0f, cw - 1);
        const uint32_t cy0 = whole(y0f / 2.0f, ch - 1);
        const uint32_t cx1 = std::max(cx0 + 1, whole((x0f + span) / 2.0f, cw));
        const uint32_t cy1 = std::max(cy0 + 1, whole((y0f + span) / 2.0f, ch));
        vImage_Buffer in_uv{const_cast<uint8_t*>(src_uv) + static_cast<size_t>(cy0) * frame.width + cx0 * 2,
                            cy1 - cy0, cx1 - cx0, frame.width};
        vImage_Buffer out_uv{tile_uv.data(), side / 2, side / 2, side};
        scaled = vImageScale_CbCr8(&in_uv, &out_uv, nullptr, kvImageHighQualityResampling);
        if (scaled != kvImageNoError) {
            fail("the camera scale", static_cast<int>(scaled));
            return false;
        }

        if (frame.matrix != CameraMatrix::Bt709 || frame.full_range) {
            // Camera code values to the stream's. The matrix works on 0..1;
            // its offsets are scaled to code values here.
            float m[12];
            camera_colour_matrix(frame.matrix, frame.full_range, m);
            const uint32_t half = side / 2;
            // Chroma first needs the luma as it was, so it goes to a copy.
            std::vector<uint8_t> uv_out(tile_uv.size());
            for (uint32_t cy = 0; cy < half; ++cy) {
                const uint8_t* r0 = tile_y.data() + static_cast<size_t>(cy * 2) * side;
                const uint8_t* r1 = r0 + side;
                const uint8_t* c = tile_uv.data() + static_cast<size_t>(cy) * side;
                uint8_t* o = uv_out.data() + static_cast<size_t>(cy) * side;
                for (uint32_t cx = 0; cx < half; ++cx) {
                    const float yv = (r0[cx * 2] + r0[cx * 2 + 1] + r1[cx * 2] + r1[cx * 2 + 1]) * 0.25f;
                    const float cb = c[cx * 2];
                    const float cr = c[cx * 2 + 1];
                    o[cx * 2] = clamp8(m[4] * yv + m[5] * cb + m[6] * cr + m[7] * 255.0f);
                    o[cx * 2 + 1] = clamp8(m[8] * yv + m[9] * cb + m[10] * cr + m[11] * 255.0f);
                }
            }
            for (uint32_t y = 0; y < side; ++y) {
                uint8_t* row = tile_y.data() + static_cast<size_t>(y) * side;
                const uint8_t* c = tile_uv.data() + static_cast<size_t>(y / 2) * side;
                for (uint32_t x = 0; x < side; ++x) {
                    const uint32_t cx = (x / 2) * 2;
                    row[x] = clamp8(m[0] * row[x] + m[1] * c[cx] + m[2] * c[cx + 1] + m[3] * 255.0f);
                }
            }
            tile_uv.swap(uv_out);
        }
        tile_side = side;
        tile_serial = frame.serial;
        tile_crop = camera.crop;
        return true;
    }

    // Draws the camera into `picture` and keeps what was under it.
    bool draw(CVPixelBufferRef picture, const Camera& camera) {
        if (!camera.frame) return false;
        const PixelRect rect = camera_rect({0, 0, width, height}, camera.placement);
        if (rect.width == 0 || rect.width != rect.height) return false;
        const uint32_t side = rect.width;
        if (!build_tile(camera, side)) return false;
        build_mask(side);

        if (CVPixelBufferLockBaseAddress(picture, 0) != kCVReturnSuccess) return false;
        uint8_t* y = static_cast<uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(picture, 0));
        uint8_t* uv = static_cast<uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(picture, 1));
        const size_t y_stride = CVPixelBufferGetBytesPerRowOfPlane(picture, 0);
        const size_t uv_stride = CVPixelBufferGetBytesPerRowOfPlane(picture, 1);
        const bool ok = y && uv;
        if (ok) {
            patch_rect = rect;
            patch_y.resize(static_cast<size_t>(side) * side);
            patch_uv.resize(static_cast<size_t>(side) * (side / 2));
            for (uint32_t row = 0; row < side; ++row) {
                uint8_t* dst = y + static_cast<size_t>(rect.y + row) * y_stride + rect.x;
                std::memcpy(patch_y.data() + static_cast<size_t>(row) * side, dst, side);
                const uint8_t* tile = tile_y.data() + static_cast<size_t>(row) * side;
                const uint8_t* mask = mask_y.data() + static_cast<size_t>(row) * side;
                for (uint32_t x = 0; x < side; ++x) {
                    const uint32_t a = mask[x];
                    if (a == 255) {
                        dst[x] = tile[x];
                    } else if (a != 0) {
                        dst[x] = static_cast<uint8_t>((dst[x] * (255 - a) + tile[x] * a + 127) / 255);
                    }
                }
            }
            const uint32_t half = side / 2;
            for (uint32_t row = 0; row < half; ++row) {
                uint8_t* dst = uv + static_cast<size_t>(rect.y / 2 + row) * uv_stride + rect.x;
                std::memcpy(patch_uv.data() + static_cast<size_t>(row) * side, dst, side);
                const uint8_t* tile = tile_uv.data() + static_cast<size_t>(row) * side;
                const uint8_t* mask = mask_uv.data() + static_cast<size_t>(row) * half;
                for (uint32_t x = 0; x < half; ++x) {
                    const uint32_t a = mask[x];
                    if (a == 255) {
                        dst[x * 2] = tile[x * 2];
                        dst[x * 2 + 1] = tile[x * 2 + 1];
                    } else if (a != 0) {
                        dst[x * 2] = static_cast<uint8_t>((dst[x * 2] * (255 - a) + tile[x * 2] * a + 127) / 255);
                        dst[x * 2 + 1] =
                            static_cast<uint8_t>((dst[x * 2 + 1] * (255 - a) + tile[x * 2 + 1] * a + 127) / 255);
                    }
                }
            }
        }
        CVPixelBufferUnlockBaseAddress(picture, 0);
        return ok;
    }

    // `last` copied into `picture`, with the game picture back where the
    // camera was.
    bool copy_last(CVPixelBufferRef picture) {
        if (CVPixelBufferLockBaseAddress(last, kCVPixelBufferLock_ReadOnly) != kCVReturnSuccess) return false;
        if (CVPixelBufferLockBaseAddress(picture, 0) != kCVReturnSuccess) {
            CVPixelBufferUnlockBaseAddress(last, kCVPixelBufferLock_ReadOnly);
            return false;
        }
        bool ok = true;
        for (size_t plane = 0; plane < 2 && ok; ++plane) {
            const uint8_t* src = static_cast<const uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(last, plane));
            uint8_t* dst = static_cast<uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(picture, plane));
            const size_t src_stride = CVPixelBufferGetBytesPerRowOfPlane(last, plane);
            const size_t dst_stride = CVPixelBufferGetBytesPerRowOfPlane(picture, plane);
            const size_t rows = CVPixelBufferGetHeightOfPlane(picture, plane);
            if (!src || !dst) {
                ok = false;
            } else if (src_stride == dst_stride) {
                std::memcpy(dst, src, src_stride * rows);
            } else {
                for (size_t row = 0; row < rows; ++row) {
                    std::memcpy(dst + row * dst_stride, src + row * src_stride, width);
                }
            }
        }
        if (ok && last_camera) {
            const uint32_t side = patch_rect.width;
            uint8_t* y = static_cast<uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(picture, 0));
            uint8_t* uv = static_cast<uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(picture, 1));
            const size_t y_stride = CVPixelBufferGetBytesPerRowOfPlane(picture, 0);
            const size_t uv_stride = CVPixelBufferGetBytesPerRowOfPlane(picture, 1);
            for (uint32_t row = 0; row < side; ++row) {
                std::memcpy(y + static_cast<size_t>(patch_rect.y + row) * y_stride + patch_rect.x,
                            patch_y.data() + static_cast<size_t>(row) * side, side);
            }
            for (uint32_t row = 0; row < side / 2; ++row) {
                std::memcpy(uv + static_cast<size_t>(patch_rect.y / 2 + row) * uv_stride + patch_rect.x,
                            patch_uv.data() + static_cast<size_t>(row) * side, side);
            }
        }
        CVPixelBufferUnlockBaseAddress(picture, 0);
        CVPixelBufferUnlockBaseAddress(last, kCVPixelBufferLock_ReadOnly);
        if (ok) CVBufferPropagateAttachments(last, picture);
        return ok;
    }
};

MacCameraComposer::MacCameraComposer() : impl_(std::make_unique<Impl>()) {}
MacCameraComposer::~MacCameraComposer() = default;

MacCameraComposer::Result MacCameraComposer::compose(CVPixelBufferRef source, uint32_t width, uint32_t height,
                                                     const Camera* camera) {
    Result result;
    if (!source || width < 2 || height < 2) return result;
    @autoreleasepool {
        if (!impl_->ensure(width, height)) return result;
        // The last picture goes back to the pool first. The encoder is done
        // with it (a stream encode waits for its frame), so the pool gives
        // the same buffer again and a moving game needs one buffer, not two.
        // A buffer that something still holds is not given out by the pool.
        if (impl_->last) {
            CVPixelBufferRelease(impl_->last);
            impl_->last = nullptr;
            impl_->last_camera = false;
        }
        CVPixelBufferRef picture = impl_->take();
        if (!picture) return result;
        const OSStatus status = VTPixelTransferSessionTransferImage(impl_->transfer, source, picture);
        if (status != noErr) {
            impl_->fail("the scale", static_cast<int>(status));
            CVPixelBufferRelease(picture);
            return result;
        }
        result.camera_drawn = camera && impl_->draw(picture, *camera);
        impl_->keep(picture, result.camera_drawn);
        result.picture = picture;
    }
    return result;
}

MacCameraComposer::Result MacCameraComposer::recompose(const Camera* camera) {
    Result result;
    if (!impl_->last || !impl_->pool) return result;
    @autoreleasepool {
        CVPixelBufferRef picture = impl_->take();
        if (!picture) return result;
        if (!impl_->copy_last(picture)) {
            CVPixelBufferRelease(picture);
            return result;
        }
        result.camera_drawn = camera && impl_->draw(picture, *camera);
        impl_->keep(picture, result.camera_drawn);
        result.picture = picture;
    }
    return result;
}

bool MacCameraComposer::has_picture() const {
    return impl_->last != nullptr;
}

bool MacCameraComposer::last_has_camera() const {
    return impl_->last != nullptr && impl_->last_camera;
}

void MacCameraComposer::reset() {
    impl_->release();
}

}  // namespace mello::video
