// Facecam geometry: where the camera square sits in the stream picture, the
// part of the camera picture it shows, its cut corners and its colours.
// Pure rules, no GPU and no camera.

#include <gtest/gtest.h>

#include <cmath>

#include "video/camera_layout.hpp"

using namespace mello::video;

namespace {

const CameraSpot kSpots[] = {CameraSpot::TopRight,    CameraSpot::TopLeft,    CameraSpot::MiddleLeft,
                             CameraSpot::MiddleRight, CameraSpot::BottomLeft, CameraSpot::BottomRight};
const CameraSize kSizes[] = {CameraSize::Small, CameraSize::Medium, CameraSize::Large};

struct Size {
    uint32_t w;
    uint32_t h;
};
// The encode sizes of the presets, an ultrawide and a 4:3 source.
const Size kPictures[] = {{1920, 1080}, {1280, 720}, {960, 540}, {640, 360},
                          {2576, 1080}, {1728, 1080}, {960, 720}};

}  // namespace

TEST(CameraLayout, TopRightMediumOn1080p) {
    const PixelRect r = camera_rect({0, 0, 1920, 1080}, {CameraSpot::TopRight, CameraSize::Medium});
    // 24 % of 1080 is 259.2: an even 258. The margin is 1.6 % of 1080,
    // 17.28: an even 18.
    EXPECT_EQ(r.width, 258u);
    EXPECT_EQ(r.height, 258u);
    EXPECT_EQ(r.y, 18u);
    EXPECT_EQ(r.x, 1920u - 18u - 258u);
}

TEST(CameraLayout, EverySpotAndSizeStaysInsideThePictureOnEvenPixels) {
    for (const Size& p : kPictures) {
        const PixelRect picture{0, 0, p.w, p.h};
        for (CameraSpot spot : kSpots) {
            for (CameraSize size : kSizes) {
                const PixelRect r = camera_rect(picture, {spot, size});
                ASSERT_GT(r.width, 0u) << p.w << "x" << p.h;
                EXPECT_EQ(r.width, r.height);
                EXPECT_EQ(r.width % 2, 0u);
                EXPECT_EQ(r.x % 2, 0u);
                EXPECT_EQ(r.y % 2, 0u);
                EXPECT_LE(r.x + r.width, p.w);
                EXPECT_LE(r.y + r.height, p.h);
            }
        }
    }
}

TEST(CameraLayout, TheSizeIsAFractionOfThePictureHeightAtEveryRung) {
    // The camera keeps its share of the picture when the quality controller
    // changes the encode size.
    for (const Size& p : kPictures) {
        for (CameraSize size : kSizes) {
            const PixelRect r = camera_rect({0, 0, p.w, p.h}, {CameraSpot::TopRight, size});
            EXPECT_NEAR(static_cast<float>(r.height) / p.h, camera_side_fraction(size), 2.0f / p.h + 0.001f);
        }
    }
}

TEST(CameraLayout, TheSpotsMirrorEachOther) {
    const PixelRect picture{0, 0, 1920, 1080};
    const CameraSize size = CameraSize::Medium;
    const PixelRect tr = camera_rect(picture, {CameraSpot::TopRight, size});
    const PixelRect tl = camera_rect(picture, {CameraSpot::TopLeft, size});
    const PixelRect ml = camera_rect(picture, {CameraSpot::MiddleLeft, size});
    const PixelRect mr = camera_rect(picture, {CameraSpot::MiddleRight, size});
    const PixelRect bl = camera_rect(picture, {CameraSpot::BottomLeft, size});
    const PixelRect br = camera_rect(picture, {CameraSpot::BottomRight, size});
    EXPECT_EQ(tl.y, tr.y);
    EXPECT_EQ(bl.y, br.y);
    EXPECT_EQ(ml.y, mr.y);
    EXPECT_EQ(tl.x, ml.x);
    EXPECT_EQ(tl.x, bl.x);
    EXPECT_EQ(tr.x, mr.x);
    EXPECT_EQ(tr.x, br.x);
    // The same distance to the left and to the right edge, and to the top
    // and the bottom edge.
    EXPECT_EQ(tl.x, 1920u - (tr.x + tr.width));
    EXPECT_EQ(tl.y, 1080u - (bl.y + bl.height));
    // The middle spots sit in the middle of the height.
    EXPECT_NEAR(static_cast<int>(ml.y + ml.height / 2), 540, 1);
}

TEST(CameraLayout, TheCameraStaysOffTheBlackBars) {
    // A 4:3 game in a 16:9 output: the picture is 1440 wide, 240 in.
    const PixelRect picture{240, 0, 1440, 1080};
    const PixelRect tr = camera_rect(picture, {CameraSpot::TopRight, CameraSize::Medium});
    const PixelRect tl = camera_rect(picture, {CameraSpot::TopLeft, CameraSize::Medium});
    EXPECT_GE(tl.x, 240u);
    EXPECT_LE(tr.x + tr.width, 240u + 1440u);
    // An ultrawide game in a 16:9 output: bars above and below.
    const PixelRect wide{0, 140, 1920, 800};
    const PixelRect top = camera_rect(wide, {CameraSpot::TopRight, CameraSize::Large});
    const PixelRect bottom = camera_rect(wide, {CameraSpot::BottomRight, CameraSize::Large});
    EXPECT_GE(top.y, 140u);
    EXPECT_LE(bottom.y + bottom.height, 140u + 800u);
}

TEST(CameraLayout, APictureTooSmallGetsNoCamera) {
    EXPECT_EQ(camera_rect({0, 0, 8, 8}, {}).width, 0u);
    EXPECT_EQ(camera_rect({0, 0, 0, 0}, {}).width, 0u);
    // 24 % of 60 lines is under the smallest camera.
    EXPECT_EQ(camera_rect({0, 0, 160, 60}, {}).width, 0u);
}

TEST(CameraCrop, TheDefaultIsTheMiddleSquare) {
    const float aspect = 16.0f / 9.0f;
    const CropUv uv = camera_crop_uv(CameraCrop{}, aspect);
    EXPECT_NEAR(uv.v0, 0.0f, 1e-5f);
    EXPECT_NEAR(uv.v1, 1.0f, 1e-5f);
    // A square of the full height is 9/16 of the width, centred.
    EXPECT_NEAR(uv.u1 - uv.u0, 9.0f / 16.0f, 1e-5f);
    EXPECT_NEAR((uv.u0 + uv.u1) * 0.5f, 0.5f, 1e-5f);
}

TEST(CameraCrop, ACropNeverLeavesTheCameraPicture) {
    const float aspects[] = {16.0f / 9.0f, 4.0f / 3.0f, 1.0f, 9.0f / 16.0f};
    const CameraCrop crops[] = {{0.0f, 0.0f, 0.5f}, {1.0f, 1.0f, 0.5f}, {0.5f, 0.5f, 3.0f},
                                {-2.0f, 0.4f, 0.3f}, {0.9f, 0.1f, 0.8f}};
    for (float aspect : aspects) {
        for (const CameraCrop& crop : crops) {
            const CropUv uv = camera_crop_uv(crop, aspect);
            EXPECT_GE(uv.u0, -1e-5f);
            EXPECT_GE(uv.v0, -1e-5f);
            EXPECT_LE(uv.u1, 1.0f + 1e-5f);
            EXPECT_LE(uv.v1, 1.0f + 1e-5f);
            // Square in pixels: the width share times the aspect is the
            // height share.
            EXPECT_NEAR((uv.u1 - uv.u0) * aspect, uv.v1 - uv.v0, 1e-4f);
        }
    }
}

TEST(CameraMask, TheCornersAreCutAndTheMiddleIsFull) {
    EXPECT_FLOAT_EQ(camera_mask_alpha(0.5f, 0.5f, 0.0f), 1.0f);
    // The middle of each side is inside.
    EXPECT_FLOAT_EQ(camera_mask_alpha(0.5f, 0.01f, 0.0f), 1.0f);
    EXPECT_FLOAT_EQ(camera_mask_alpha(0.99f, 0.5f, 0.0f), 1.0f);
    // The four corners are outside.
    EXPECT_FLOAT_EQ(camera_mask_alpha(0.02f, 0.02f, 0.0f), 0.0f);
    EXPECT_FLOAT_EQ(camera_mask_alpha(0.98f, 0.02f, 0.0f), 0.0f);
    EXPECT_FLOAT_EQ(camera_mask_alpha(0.02f, 0.98f, 0.0f), 0.0f);
    EXPECT_FLOAT_EQ(camera_mask_alpha(0.98f, 0.98f, 0.0f), 0.0f);
    // The cut starts at 27 % of the side: just inside it is in, just
    // outside it is out.
    EXPECT_FLOAT_EQ(camera_mask_alpha(kCameraCornerCut + 0.01f, 0.0f, 0.0f), 1.0f);
    EXPECT_FLOAT_EQ(camera_mask_alpha(kCameraCornerCut - 0.01f, 0.0f, 0.0f), 0.0f);
    // Outside the square: nothing.
    EXPECT_FLOAT_EQ(camera_mask_alpha(1.2f, 0.5f, 0.0f), 0.0f);
}

TEST(CameraMask, TheSoftEdgeIsHalfOnTheCutLine) {
    // A point on the cut line of the top-left corner.
    const float u = kCameraCornerCut * 0.5f;
    const float v = kCameraCornerCut * 0.5f;
    EXPECT_NEAR(camera_mask_alpha(u, v, 0.01f), 0.5f, 1e-3f);
}

TEST(CameraColour, ABt709StudioCameraIsLeftAsItIs) {
    float m[12];
    camera_colour_matrix(CameraMatrix::Bt709, false, m);
    const float identity[12] = {1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0};
    for (int i = 0; i < 12; ++i) EXPECT_NEAR(m[i], identity[i], 1e-5f) << i;
}

namespace {
void apply(const float m[12], const float in[3], float out[3]) {
    for (int i = 0; i < 3; ++i) {
        out[i] = m[i * 4] * in[0] + m[i * 4 + 1] * in[1] + m[i * 4 + 2] * in[2] + m[i * 4 + 3];
    }
}
}  // namespace

TEST(CameraColour, GreyStaysGreyAndTheRangeIsStudio) {
    for (CameraMatrix matrix : {CameraMatrix::Bt709, CameraMatrix::Bt601}) {
        float m[12];
        // Full range white and black go to studio 235 and 16.
        camera_colour_matrix(matrix, true, m);
        float out[3];
        const float white[3] = {1.0f, 128.0f / 255.0f, 128.0f / 255.0f};
        apply(m, white, out);
        EXPECT_NEAR(out[0] * 255.0f, 235.0f, 0.5f);
        EXPECT_NEAR(out[1] * 255.0f, 128.0f, 0.5f);
        EXPECT_NEAR(out[2] * 255.0f, 128.0f, 0.5f);
        const float black[3] = {0.0f, 128.0f / 255.0f, 128.0f / 255.0f};
        apply(m, black, out);
        EXPECT_NEAR(out[0] * 255.0f, 16.0f, 0.5f);
        // A studio range grey keeps its level.
        camera_colour_matrix(matrix, false, m);
        const float grey[3] = {126.0f / 255.0f, 128.0f / 255.0f, 128.0f / 255.0f};
        apply(m, grey, out);
        EXPECT_NEAR(out[0] * 255.0f, 126.0f, 0.5f);
        EXPECT_NEAR(out[1] * 255.0f, 128.0f, 0.5f);
        EXPECT_NEAR(out[2] * 255.0f, 128.0f, 0.5f);
    }
}

TEST(CameraColour, ABt601RedBecomesTheBt709Red) {
    // Pure red, studio range. BT.601: Y 81, Cb 90, Cr 240. BT.709: Y 63,
    // Cb 102, Cr 240.
    float m[12];
    camera_colour_matrix(CameraMatrix::Bt601, false, m);
    const float red601[3] = {81.0f / 255.0f, 90.0f / 255.0f, 240.0f / 255.0f};
    float out[3];
    apply(m, red601, out);
    EXPECT_NEAR(out[0] * 255.0f, 63.0f, 1.5f);
    EXPECT_NEAR(out[1] * 255.0f, 102.0f, 1.5f);
    EXPECT_NEAR(out[2] * 255.0f, 240.0f, 1.5f);
}
