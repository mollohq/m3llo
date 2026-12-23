#pragma once
// macOS: one camera picture of the OS (a CVPixelBuffer) as a CameraFrame.
// Shared by the two camera readers (camera_cmio.mm, camera_avf.mm).

#if defined(__APPLE__)

#include "camera_source.hpp"

#include <CoreVideo/CoreVideo.h>

#include <memory>
#include <string>

namespace mello::video {

/// True for the pixel formats `camera_frame_from_pixels` reads: NV12 in
/// video or full range, and the two packed 4:2:2 formats of USB cameras
/// (UYVY as '2vuy', YUYV as 'yuvs').
bool camera_pixel_format_is_read(OSType format);

/// A copy of `pixels` as an NV12 frame from `pool`. A picture of twice
/// `kCameraHeight` lines or more is scaled down by a whole factor. The
/// frame has its size, its colour matrix and its range; the caller sets
/// the serial and the time. Null for a format that is not read.
std::shared_ptr<CameraFrame> camera_frame_from_pixels(CVPixelBufferRef pixels, CameraFramePool& pool);

/// The format the CoreMediaIO reader takes for the camera `id` (an id of
/// the camera list): its size and the frame rate it asks for. It reads the
/// properties of the device only and opens no camera. False when
/// CoreMediaIO has no raw format of that camera that the reader reads; the
/// capture session of AVFoundation then reads the camera. camera_cmio.mm.
struct CameraFormatChoice {
    int32_t width = 0;
    int32_t height = 0;
    double rate = 0.0;
};
bool cmio_camera_format(const std::string& id, CameraFormatChoice* out);

}  // namespace mello::video

#endif
