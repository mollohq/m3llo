#pragma once
// Where the camera sits in the stream picture, and which part of the camera
// picture it shows. Pure: no OS part, testable without a GPU.
//
// The camera is a square with its four corners cut (an octagon). Its place is
// given as fractions of the game picture, so it keeps its place at every
// encode size. The game picture is the part of the output that holds the
// game: black bars beside a source of another aspect are not part of it.

#include <cstdint>

namespace mello::video {

/// The six places of the camera in the game picture.
enum class CameraSpot : uint32_t {
    TopRight = 0,  ///< the start value for every game
    TopLeft = 1,
    MiddleLeft = 2,
    MiddleRight = 3,
    BottomLeft = 4,
    BottomRight = 5,
};

enum class CameraSize : uint32_t {
    Small = 0,
    Medium = 1,
    Large = 2,
};

struct CameraPlacement {
    CameraSpot spot = CameraSpot::TopRight;
    CameraSize size = CameraSize::Medium;
};

/// A rectangle in output pixels.
struct PixelRect {
    uint32_t x = 0;
    uint32_t y = 0;
    uint32_t width = 0;
    uint32_t height = 0;
};

/// The side of the camera square as a fraction of the picture height.
constexpr float camera_side_fraction(CameraSize size) {
    return size == CameraSize::Small ? 0.18f : size == CameraSize::Large ? 0.31f : 0.24f;
}

/// The distance from the camera to the edges of the picture, as a fraction
/// of the picture height. The same distance on both axes.
constexpr float kCameraMarginFraction = 0.016f;

/// How much of each side a cut corner takes. 0.27 gives the m3llo octagon.
constexpr float kCameraCornerCut = 0.27f;

/// The smallest camera square that is drawn.
constexpr uint32_t kCameraMinSide = 16;

/// The camera square for a game picture at `picture` inside the output.
///
/// The square has an even side and sits on even coordinates (NV12 chroma is
/// half size). It never leaves the picture. A picture too small for a camera
/// of `kCameraMinSide` gives an empty rectangle: nothing is drawn.
PixelRect camera_rect(const PixelRect& picture, CameraPlacement placement);

/// The part of the camera picture that the square shows.
///
/// `cx` and `cy` are the middle, as fractions of the camera width and height.
/// `side` is the side of the square as a fraction of the camera height, so
/// 1.0 is the largest square the camera picture holds.
struct CameraCrop {
    float cx = 0.5f;
    float cy = 0.5f;
    float side = 1.0f;
};

/// `crop` moved and sized so that the whole square is inside a camera
/// picture of `aspect` (width / height). A camera taller than wide gets a
/// smaller largest square.
CameraCrop clamp_camera_crop(CameraCrop crop, float aspect);

/// The crop as texture coordinates of the camera picture: u0, v0, u1, v1.
struct CropUv {
    float u0 = 0.0f;
    float v0 = 0.0f;
    float u1 = 1.0f;
    float v1 = 1.0f;
};
CropUv camera_crop_uv(const CameraCrop& crop, float aspect);

/// How much of the camera covers the point (`u`, `v`) of its square, 0 to 1,
/// both in 0..1. `soft` is the width of the soft edge on the cut corners, as
/// a fraction of the side. The shader of the draw holds the same rule.
float camera_mask_alpha(float u, float v, float soft);

/// The colour matrix of the camera samples.
enum class CameraMatrix : uint32_t {
    Bt709 = 0,
    Bt601 = 1,
};

/// The 3 x 4 matrix that takes camera Y, Cb, Cr (0..1, as a shader samples
/// them) to the stream's Y, Cb, Cr: BT.709, studio range. Row major, the
/// fourth value of a row is its offset.
void camera_colour_matrix(CameraMatrix matrix, bool full_range, float out[12]);

}  // namespace mello::video
