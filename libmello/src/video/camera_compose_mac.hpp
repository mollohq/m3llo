#pragma once
// The camera in the stream picture of a macOS host.
//
// A macOS host with no camera gives the captured BGRA picture to VideoToolbox
// as it is, and the encoder scales it. With a camera the picture needs a
// place to draw on that is ours: the captured buffer belongs to the capture,
// and a game clip replay reads the same one.
//
// So, while a camera is in the stream, this class makes the picture the
// encoder gets:
//  1. VideoToolbox scales the captured picture to the encode size as NV12,
//     into a buffer of a small pool. This is the work the encoder did
//     inside itself before; it moves, it is not added.
//  2. The camera square is drawn into that buffer on the CPU. The square is
//     a few percent of the picture, so the cost is small.
//  3. The part of the game picture under the square is kept (the patch).
//     For a still game picture, `recompose` copies the last picture, puts
//     the patch back and draws the camera of now.
//
// The octagon, the place and the colours follow camera_layout.hpp, as the
// Windows draw does.
//
// Threads: the encode thread only.

#if defined(__APPLE__)

#include "camera_layout.hpp"
#include "camera_source.hpp"

#include <CoreVideo/CoreVideo.h>

#include <memory>

namespace mello::video {

class MacCameraComposer {
public:
    MacCameraComposer();
    ~MacCameraComposer();
    MacCameraComposer(const MacCameraComposer&) = delete;
    MacCameraComposer& operator=(const MacCameraComposer&) = delete;

    /// The camera of one picture. The frame is valid during the call.
    struct Camera {
        const CameraFrame* frame = nullptr;
        CameraCrop crop{};
        CameraPlacement placement{};
    };

    struct Result {
        /// The picture for the encoder, retained for the caller. Null when
        /// the picture could not be made.
        CVPixelBufferRef picture = nullptr;
        bool camera_drawn = false;
    };

    /// `source` scaled to `width` x `height` as NV12, with `camera` drawn in
    /// (null: no camera in this picture).
    Result compose(CVPixelBufferRef source, uint32_t width, uint32_t height, const Camera* camera);

    /// The last picture again, with the camera of now, or with none when
    /// `camera` is null. Null when there is no last picture.
    Result recompose(const Camera* camera);

    /// True when `recompose` has a picture to work on.
    bool has_picture() const;
    /// True when the last picture shows a camera.
    bool last_has_camera() const;

    /// Frees the buffers. The next `compose` makes them again.
    void reset();

private:
    struct Impl;
    std::unique_ptr<Impl> impl_;
};

}  // namespace mello::video

#endif
