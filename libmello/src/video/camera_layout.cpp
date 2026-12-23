#include "camera_layout.hpp"

#include <algorithm>
#include <cmath>

namespace mello::video {

PixelRect camera_rect(const PixelRect& picture, CameraPlacement placement) {
    PixelRect out{};
    if (picture.width < kCameraMinSide || picture.height < kCameraMinSide) return out;

    const float h = static_cast<float>(picture.height);
    // An even margin and an even side: the square then sits on even
    // coordinates at the same distance from the left and the right edge.
    uint32_t margin = (static_cast<uint32_t>(std::lround(h * kCameraMarginFraction)) + 1) & ~1u;
    uint32_t side = static_cast<uint32_t>(std::lround(h * camera_side_fraction(placement.size))) & ~1u;

    // A narrow picture: the camera gives way, the margin goes first.
    const uint32_t shortest = std::min(picture.width, picture.height);
    if (side + 2 * margin > shortest) margin = 0;
    if (side > shortest) side = shortest & ~1u;
    if (side < kCameraMinSide) return out;

    const bool left = placement.spot == CameraSpot::TopLeft ||
                      placement.spot == CameraSpot::MiddleLeft ||
                      placement.spot == CameraSpot::BottomLeft;
    const bool top = placement.spot == CameraSpot::TopLeft || placement.spot == CameraSpot::TopRight;
    const bool bottom = placement.spot == CameraSpot::BottomLeft ||
                        placement.spot == CameraSpot::BottomRight;

    uint32_t x = left ? picture.x + margin : picture.x + picture.width - margin - side;
    uint32_t y = 0;
    if (top) {
        y = picture.y + margin;
    } else if (bottom) {
        y = picture.y + picture.height - margin - side;
    } else {
        y = picture.y + (picture.height - side) / 2;
    }

    // Even already for a picture on even coordinates, which a converter
    // gives. For any other picture: round down, into the picture.
    out.x = x & ~1u;
    out.y = y & ~1u;
    out.width = side;
    out.height = side;
    return out;
}

CameraCrop clamp_camera_crop(CameraCrop crop, float aspect) {
    if (!(aspect > 0.0f)) aspect = 1.0f;
    // The largest square: the camera height, or the width of a tall camera.
    const float max_side = std::min(1.0f, aspect);
    crop.side = std::clamp(crop.side, 0.05f, max_side);
    const float half_v = crop.side * 0.5f;           // of the height
    const float half_u = crop.side * 0.5f / aspect;  // of the width
    crop.cx = std::clamp(crop.cx, half_u, 1.0f - half_u);
    crop.cy = std::clamp(crop.cy, half_v, 1.0f - half_v);
    return crop;
}

CropUv camera_crop_uv(const CameraCrop& crop, float aspect) {
    const CameraCrop c = clamp_camera_crop(crop, aspect);
    if (!(aspect > 0.0f)) aspect = 1.0f;
    const float half_v = c.side * 0.5f;
    const float half_u = c.side * 0.5f / aspect;
    return {c.cx - half_u, c.cy - half_v, c.cx + half_u, c.cy + half_v};
}

float camera_mask_alpha(float u, float v, float soft) {
    if (u < 0.0f || u > 1.0f || v < 0.0f || v > 1.0f) return 0.0f;
    const float px = std::fabs(u - 0.5f);
    const float py = std::fabs(v - 0.5f);
    // The cut corner is the line px + py = 1 - cut. The distance to it,
    // positive inside.
    const float d = (1.0f - kCameraCornerCut - (px + py)) * 0.70710678f;
    if (!(soft > 0.0f)) return d >= 0.0f ? 1.0f : 0.0f;
    return std::clamp(d / soft + 0.5f, 0.0f, 1.0f);
}

namespace {

struct Mat3 {
    double m[3][3];
};

// R'G'B' (0..1) from Y'PbPr (Y 0..1, Pb and Pr -0.5..0.5) for a matrix with
// the luma weights kr and kb.
Mat3 ypbpr_to_rgb(double kr, double kb) {
    const double kg = 1.0 - kr - kb;
    return {{{1.0, 0.0, 2.0 * (1.0 - kr)},
             {1.0, -2.0 * (1.0 - kb) * kb / kg, -2.0 * (1.0 - kr) * kr / kg},
             {1.0, 2.0 * (1.0 - kb), 0.0}}};
}

Mat3 rgb_to_ypbpr(double kr, double kb) {
    const double kg = 1.0 - kr - kb;
    return {{{kr, kg, kb},
             {-0.5 * kr / (1.0 - kb), -0.5 * kg / (1.0 - kb), 0.5},
             {0.5, -0.5 * kg / (1.0 - kr), -0.5 * kb / (1.0 - kr)}}};
}

Mat3 mul(const Mat3& a, const Mat3& b) {
    Mat3 r{};
    for (int i = 0; i < 3; ++i) {
        for (int j = 0; j < 3; ++j) {
            r.m[i][j] = a.m[i][0] * b.m[0][j] + a.m[i][1] * b.m[1][j] + a.m[i][2] * b.m[2][j];
        }
    }
    return r;
}

}  // namespace

void camera_colour_matrix(CameraMatrix matrix, bool full_range, float out[12]) {
    // Camera code values (0..1 of 255) to Y'PbPr.
    const double in_y_scale = full_range ? 1.0 : 255.0 / 219.0;
    const double in_y_off = full_range ? 0.0 : -16.0 / 255.0;
    const double in_c_scale = full_range ? 1.0 : 255.0 / 224.0;
    const double in_c_off = -128.0 / 255.0;

    // Y'PbPr of the camera matrix to Y'PbPr of BT.709.
    Mat3 convert{{{1, 0, 0}, {0, 1, 0}, {0, 0, 1}}};
    if (matrix == CameraMatrix::Bt601) {
        convert = mul(rgb_to_ypbpr(0.2126, 0.0722), ypbpr_to_rgb(0.299, 0.114));
    }

    // Y'PbPr to studio range code values (0..1 of 255).
    const double out_scale[3] = {219.0 / 255.0, 224.0 / 255.0, 224.0 / 255.0};
    const double out_off[3] = {16.0 / 255.0, 128.0 / 255.0, 128.0 / 255.0};
    const double in_scale[3] = {in_y_scale, in_c_scale, in_c_scale};
    const double in_off[3] = {in_y_off, in_c_off, in_c_off};

    for (int i = 0; i < 3; ++i) {
        double offset = out_off[i];
        for (int j = 0; j < 3; ++j) {
            const double k = out_scale[i] * convert.m[i][j] * in_scale[j];
            out[i * 4 + j] = static_cast<float>(k);
            offset += out_scale[i] * convert.m[i][j] * in_scale[j] * in_off[j];
        }
        out[i * 4 + 3] = static_cast<float>(offset);
    }
}

}  // namespace mello::video
