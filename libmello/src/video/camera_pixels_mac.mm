#include "camera_pixels_mac.hpp"

#include <algorithm>
#include <cstring>

namespace mello::video {

namespace {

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

// Packed 4:2:2 to NV12. `y0` is the place of the first luma sample in a
// group of four bytes (1 for UYVY, 0 for YUYV); the chroma of two rows
// becomes one row.
void packed422_to_nv12(const uint8_t* src, size_t stride, uint32_t w, uint32_t h, uint32_t y0, uint8_t* dst) {
    const uint32_t c0 = y0 == 0 ? 1 : 0;  // Cb; Cr follows two bytes later
    for (uint32_t row = 0; row < h; ++row) {
        const uint8_t* in = src + static_cast<size_t>(row) * stride;
        uint8_t* out = dst + static_cast<size_t>(row) * w;
        for (uint32_t x = 0; x < w; ++x) out[x] = in[x * 2 + y0];
    }
    uint8_t* dst_uv = dst + static_cast<size_t>(w) * h;
    for (uint32_t row = 0; row < h / 2; ++row) {
        const uint8_t* a = src + static_cast<size_t>(row * 2) * stride;
        const uint8_t* b = a + stride;
        uint8_t* out = dst_uv + static_cast<size_t>(row) * w;
        for (uint32_t x = 0; x < w / 2; ++x) {
            out[x * 2] = static_cast<uint8_t>((a[x * 4 + c0] + b[x * 4 + c0] + 1) / 2);
            out[x * 2 + 1] = static_cast<uint8_t>((a[x * 4 + c0 + 2] + b[x * 4 + c0 + 2] + 1) / 2);
        }
    }
}

}  // namespace

bool camera_pixel_format_is_read(OSType format) {
    return format == kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange ||
           format == kCVPixelFormatType_420YpCbCr8BiPlanarFullRange || format == kCVPixelFormatType_422YpCbCr8 ||
           format == kCVPixelFormatType_422YpCbCr8_yuvs;
}

std::shared_ptr<CameraFrame> camera_frame_from_pixels(CVPixelBufferRef pixels, CameraFramePool& pool) {
    if (!pixels) return nullptr;
    const OSType type = CVPixelBufferGetPixelFormatType(pixels);
    if (!camera_pixel_format_is_read(type)) return nullptr;
    if (CVPixelBufferLockBaseAddress(pixels, kCVPixelBufferLock_ReadOnly) != kCVReturnSuccess) return nullptr;

    std::shared_ptr<CameraFrame> frame;
    const bool planar = CVPixelBufferIsPlanar(pixels);
    if (planar) {
        const uint32_t src_w = static_cast<uint32_t>(CVPixelBufferGetWidthOfPlane(pixels, 0));
        const uint32_t src_h = static_cast<uint32_t>(CVPixelBufferGetHeightOfPlane(pixels, 0));
        const uint8_t* y = static_cast<const uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(pixels, 0));
        const uint8_t* uv = static_cast<const uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(pixels, 1));
        const size_t y_stride = CVPixelBufferGetBytesPerRowOfPlane(pixels, 0);
        const size_t uv_stride = CVPixelBufferGetBytesPerRowOfPlane(pixels, 1);
        if (y && uv && src_w >= 2 && src_h >= 2) {
            const uint32_t factor = std::max<uint32_t>(1, src_h / kCameraHeight);
            const uint32_t w = (src_w / factor) & ~1u;
            const uint32_t h = (src_h / factor) & ~1u;
            if (w >= 2 && h >= 2) {
                frame = pool.take(w, h);
                uint8_t* dst = frame->nv12.data();
                if (factor == 1) {
                    for (uint32_t row = 0; row < h; ++row) {
                        std::memcpy(dst + static_cast<size_t>(row) * w, y + static_cast<size_t>(row) * y_stride, w);
                    }
                    uint8_t* dst_uv = dst + static_cast<size_t>(w) * h;
                    for (uint32_t row = 0; row < h / 2; ++row) {
                        std::memcpy(dst_uv + static_cast<size_t>(row) * w,
                                    uv + static_cast<size_t>(row) * uv_stride, w);
                    }
                } else {
                    downscale_nv12(y, y_stride, uv, uv_stride, factor, w, h, dst);
                }
            }
        }
    } else {
        // Packed 4:2:2 at its own size: a USB camera gives these at 720
        // lines or less.
        const uint32_t w = static_cast<uint32_t>(CVPixelBufferGetWidth(pixels)) & ~1u;
        const uint32_t h = static_cast<uint32_t>(CVPixelBufferGetHeight(pixels)) & ~1u;
        const uint8_t* src = static_cast<const uint8_t*>(CVPixelBufferGetBaseAddress(pixels));
        const size_t stride = CVPixelBufferGetBytesPerRow(pixels);
        if (src && w >= 2 && h >= 2 && stride >= static_cast<size_t>(w) * 2) {
            frame = pool.take(w, h);
            packed422_to_nv12(src, stride, w, h, type == kCVPixelFormatType_422YpCbCr8 ? 1 : 0, frame->nv12.data());
        }
    }
    CVPixelBufferUnlockBaseAddress(pixels, kCVPixelBufferLock_ReadOnly);
    if (!frame) return nullptr;

    // BT.601 only when the frame says so: HD cameras give BT.709.
    frame->matrix = CameraMatrix::Bt709;
    CFTypeRef attached = CVBufferCopyAttachment(pixels, kCVImageBufferYCbCrMatrixKey, nullptr);
    if (attached) {
        if (CFEqual(attached, kCVImageBufferYCbCrMatrix_ITU_R_601_4)) frame->matrix = CameraMatrix::Bt601;
        CFRelease(attached);
    }
    frame->full_range = type == kCVPixelFormatType_420YpCbCr8BiPlanarFullRange;
    return frame;
}

}  // namespace mello::video
