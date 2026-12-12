// Head following: face boxes in, the crop of the camera picture out. The
// motion has no clock of its own, so these tests run it on a made-up one.

#include <gtest/gtest.h>

#include <algorithm>
#include <cmath>
#include <vector>

#include "video/camera_source.hpp"
#include "video/face_motion.hpp"

using namespace mello::video;

namespace {

constexpr float kAspect = 16.0f / 9.0f;
constexpr uint64_t kFrameUs = 33'333;     // the crop is asked for 30 times per second
constexpr uint64_t kDetectUs = 500'000;   // the detector answers twice per second

// A face of `height` (a fraction of the picture height) with its middle at
// (`cx`, `cy`).
FaceBox face_at(float cx, float cy, float height) {
    FaceBox box{};
    box.height = height;
    box.width = height * 0.8f / kAspect;
    box.x = cx - box.width * 0.5f;
    box.y = cy - box.height * 0.5f;
    return box;
}

// Runs the motion from `*now` for `duration_us`: a detection of `face` (null:
// no face) every half second, a crop every frame. Returns every crop.
std::vector<CameraCrop> run(FaceMotion& motion, uint64_t* now, uint64_t duration_us, const FaceBox* face) {
    std::vector<CameraCrop> crops;
    const uint64_t end = *now + duration_us;
    uint64_t next_detect = *now;
    while (*now < end) {
        if (*now >= next_detect) {
            motion.on_detection(face, face ? 1 : 0, *now);
            next_detect += kDetectUs;
        }
        crops.push_back(motion.advance(*now));
        *now += kFrameUs;
    }
    return crops;
}

bool same(const CameraCrop& a, const CameraCrop& b, float eps = 1e-6f) {
    return std::fabs(a.cx - b.cx) < eps && std::fabs(a.cy - b.cy) < eps && std::fabs(a.side - b.side) < eps;
}

}  // namespace

TEST(FaceMotion, WithNoFaceTheCropIsTheMiddleOfThePicture) {
    FaceMotion motion(kAspect);
    uint64_t now = 1'000'000;
    for (const CameraCrop& crop : run(motion, &now, 5'000'000, nullptr)) {
        EXPECT_FLOAT_EQ(crop.cx, 0.5f);
        EXPECT_FLOAT_EQ(crop.cy, 0.5f);
        EXPECT_FLOAT_EQ(crop.side, 1.0f);
    }
    EXPECT_FALSE(motion.following());
}

TEST(FaceMotion, ANewFaceIsFollowedOnlyAfterItsHold) {
    FaceMotion motion(kAspect);
    uint64_t now = 1'000'000;
    const FaceBox face = face_at(0.3f, 0.5f, 0.3f);
    // Under one second: nothing moves.
    for (const CameraCrop& crop : run(motion, &now, 900'000, &face)) {
        EXPECT_FLOAT_EQ(crop.cx, 0.5f);
        EXPECT_FLOAT_EQ(crop.side, 1.0f);
    }
    EXPECT_FALSE(motion.following());
    // After it: the crop goes to the face.
    run(motion, &now, 3'000'000, &face);
    EXPECT_TRUE(motion.following());
    const CameraCrop crop = motion.advance(now);
    EXPECT_NEAR(crop.side, 0.3f * 2.5f, 0.01f);
    EXPECT_LT(crop.cx, 0.45f);
}

TEST(FaceMotion, AFaceSeenOnceMovesNothing) {
    FaceMotion motion(kAspect);
    uint64_t now = 1'000'000;
    const FaceBox face = face_at(0.2f, 0.4f, 0.3f);
    motion.on_detection(&face, 1, now);
    for (const CameraCrop& crop : run(motion, &now, 6'000'000, nullptr)) {
        EXPECT_FLOAT_EQ(crop.cx, 0.5f);
        EXPECT_FLOAT_EQ(crop.side, 1.0f);
    }
}

TEST(FaceMotion, AStillHeadGivesAStillCrop) {
    FaceMotion motion(kAspect);
    uint64_t now = 1'000'000;
    const FaceBox face = face_at(0.5f, 0.45f, 0.3f);
    run(motion, &now, 6'000'000, &face);  // settled on the face
    const CameraCrop settled = motion.advance(now);
    // The head sways a little: under the dead zone, a quarter of the face
    // height. The target does not change, so the crop does not move.
    const CameraCrop target = motion.target();
    for (int i = 0; i < 20; ++i) {
        const float sway = 0.02f * ((i % 2) ? 1.0f : -1.0f);
        const FaceBox moved = face_at(0.5f + sway, 0.45f + sway * 0.5f, 0.3f * (1.0f + sway));
        motion.on_detection(&moved, 1, now);
        for (int f = 0; f < 15; ++f) {
            now += kFrameUs;
            EXPECT_TRUE(same(motion.advance(now), settled, 1e-3f));
        }
        EXPECT_TRUE(same(motion.target(), target));
    }
}

TEST(FaceMotion, AStepOfTheHeadGivesOneGlideWithNoOvershoot) {
    FaceMotion motion(kAspect);
    uint64_t now = 1'000'000;
    const FaceBox before = face_at(0.4f, 0.45f, 0.3f);
    run(motion, &now, 6'000'000, &before);
    const float start = motion.advance(now).cx;

    const FaceBox after = face_at(0.6f, 0.45f, 0.3f);
    const std::vector<CameraCrop> crops = run(motion, &now, 4'000'000, &after);
    const float goal = motion.target().cx;
    ASSERT_GT(goal, start + 0.05f);
    // Every frame is nearer to the goal than the one before, and none is
    // past it.
    float last = start;
    for (const CameraCrop& crop : crops) {
        EXPECT_GE(crop.cx, last - 1e-6f);
        EXPECT_LE(crop.cx, goal + 1e-5f);
        last = crop.cx;
    }
    EXPECT_NEAR(last, goal, 0.002f);
    // 63 % of the way after the glide time (0.35 s is 10.5 frames).
    const float at_tau = crops[10].cx;
    EXPECT_NEAR((at_tau - start) / (goal - start), 0.63f, 0.08f);
}

TEST(FaceMotion, TheGlideDependsOnTimeNotOnTheNumberOfCalls) {
    const FaceBox before = face_at(0.4f, 0.45f, 0.3f);
    const FaceBox after = face_at(0.6f, 0.45f, 0.3f);
    float result[2] = {0, 0};
    const uint64_t steps[2] = {kFrameUs, kFrameUs / 4};
    for (int i = 0; i < 2; ++i) {
        FaceMotion motion(kAspect);
        uint64_t now = 1'000'000;
        run(motion, &now, 6'000'000, &before);
        motion.on_detection(&after, 1, now);
        const uint64_t end = now + 300'000;
        while (now + steps[i] <= end) {
            now += steps[i];
            motion.advance(now);
        }
        result[i] = motion.advance(end).cx;
    }
    EXPECT_NEAR(result[0], result[1], 0.003f);
}

TEST(FaceMotion, LeaningInMakesTheCropLargerSoTheHeadKeepsItsSize) {
    FaceMotion motion(kAspect);
    uint64_t now = 1'000'000;
    const FaceBox far = face_at(0.5f, 0.45f, 0.2f);
    run(motion, &now, 6'000'000, &far);
    const float far_side = motion.advance(now).side;
    const FaceBox near = face_at(0.5f, 0.45f, 0.36f);
    run(motion, &now, 6'000'000, &near);
    const float near_side = motion.advance(now).side;
    // The face share of the crop is the same at both distances.
    EXPECT_NEAR(0.2f / far_side, 0.36f / near_side, 0.01f);
}

TEST(FaceMotion, ALostFaceHoldsThenReturnsToTheMiddle) {
    FaceMotion motion(kAspect);
    uint64_t now = 1'000'000;
    const FaceBox face = face_at(0.3f, 0.45f, 0.3f);
    run(motion, &now, 6'000'000, &face);
    const CameraCrop on_face = motion.advance(now);
    ASSERT_LT(on_face.cx, 0.45f);

    // Gone for under three seconds: the crop stays.
    for (const CameraCrop& crop : run(motion, &now, 2'400'000, nullptr)) {
        EXPECT_TRUE(same(crop, on_face, 1e-3f));
    }
    // After the hold: back to the middle, at the largest size.
    run(motion, &now, 5'000'000, nullptr);
    const CameraCrop home = motion.advance(now);
    EXPECT_NEAR(home.cx, 0.5f, 0.003f);
    EXPECT_NEAR(home.cy, 0.5f, 0.003f);
    EXPECT_NEAR(home.side, 1.0f, 0.003f);
    EXPECT_FALSE(motion.following());
}

TEST(FaceMotion, ADetectorThatStopsDoesNotFreezeTheCropOnAnEmptyChair) {
    FaceMotion motion(kAspect);
    uint64_t now = 1'000'000;
    const FaceBox face = face_at(0.3f, 0.45f, 0.3f);
    run(motion, &now, 6'000'000, &face);
    // One answer with no face, then no answer at all.
    motion.on_detection(nullptr, 0, now);
    for (int i = 0; i < 300; ++i) {
        now += kFrameUs;
        motion.advance(now);
    }
    EXPECT_NEAR(motion.advance(now).cx, 0.5f, 0.003f);
}

TEST(FaceMotion, TheLargestOfTwoFacesIsFollowed) {
    FaceMotion motion(kAspect);
    uint64_t now = 1'000'000;
    const FaceBox faces[2] = {face_at(0.25f, 0.45f, 0.15f), face_at(0.7f, 0.45f, 0.32f)};
    for (int i = 0; i < 12; ++i) {
        motion.on_detection(faces, 2, now);
        for (int f = 0; f < 15; ++f) {
            now += kFrameUs;
            motion.advance(now);
        }
    }
    EXPECT_GT(motion.advance(now).cx, 0.6f);
}

TEST(FaceMotion, TheCropStaysInsideThePictureForAFaceAtTheEdge) {
    FaceMotion motion(kAspect);
    uint64_t now = 1'000'000;
    const FaceBox face = face_at(0.02f, 0.05f, 0.4f);
    for (const CameraCrop& crop : run(motion, &now, 6'000'000, &face)) {
        const CropUv uv = camera_crop_uv(crop, kAspect);
        EXPECT_GE(uv.u0, -1e-5f);
        EXPECT_GE(uv.v0, -1e-5f);
        EXPECT_LE(uv.u1, 1.0f + 1e-5f);
        EXPECT_LE(uv.v1, 1.0f + 1e-5f);
    }
}

TEST(FaceMotion, ResetPutsTheCropBackAtOnce) {
    FaceMotion motion(kAspect);
    uint64_t now = 1'000'000;
    const FaceBox face = face_at(0.3f, 0.45f, 0.3f);
    run(motion, &now, 6'000'000, &face);
    motion.reset();
    const CameraCrop crop = motion.advance(now + kFrameUs);
    EXPECT_FLOAT_EQ(crop.cx, 0.5f);
    EXPECT_FLOAT_EQ(crop.side, 1.0f);
    EXPECT_FALSE(motion.following());
}

// The test camera's face, through the motion: the crop follows its path.
TEST(FaceMotion, TheTestCameraFaceIsFollowedOnItsPath) {
    FaceMotion motion(kAspect);
    const uint32_t fps = 30;
    float min_cx = 1.0f, max_cx = 0.0f, max_side = 0.0f;
    for (uint64_t n = 0; n < 17 * fps; ++n) {
        const uint64_t now = 1'000'000 + n * 1'000'000 / fps;
        if (n % 15 == 0) {
            const FaceBox face = test_camera_face(n, fps);
            motion.on_detection(&face, 1, now);
        }
        const CameraCrop crop = motion.advance(now);
        min_cx = std::min(min_cx, crop.cx);
        max_cx = std::max(max_cx, crop.cx);
        if (n > 4 * fps) max_side = std::max(max_side, crop.side);
    }
    // The face leans to 0.30 and to 0.68 of the width, and leans in to a
    // face height of 0.47 (a crop of the full height).
    EXPECT_LT(min_cx, 0.36f);
    EXPECT_GT(max_cx, 0.62f);
    EXPECT_GT(max_side, 0.95f);
}
