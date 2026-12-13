// Facecam in the stream host: the test camera, the camera feed, the rule for
// a still game picture, and the camera in an encoded frame.
//
// The pure rules and the test camera run everywhere. The pipeline tests need
// a GPU and a hardware encoder, so they skip under CI like the other GPU
// tests of this suite.

#include <gtest/gtest.h>

#include <algorithm>
#include <atomic>
#include <chrono>
#include <cstdio>
#include <cstdlib>
#include <thread>

#include "mello.h"
#include "audio/vad.hpp"
#include "video/camera_feed.hpp"
#include "video/camera_source.hpp"
#include "video/video_pipeline.hpp"

#if defined(_WIN32) || defined(__APPLE__)
#include "facecam_test_support.hpp"
#endif
#ifdef __APPLE__
#include "video/camera_compose_mac.hpp"
#include "video/camera_pixels_mac.hpp"
#endif

using namespace mello::video;

namespace {

uint64_t now_us() {
    return static_cast<uint64_t>(std::chrono::duration_cast<std::chrono::microseconds>(
                                     std::chrono::steady_clock::now().time_since_epoch())
                                     .count());
}

// Waits until `done` is true, at most `ms`.
template <typename F>
bool wait_for(F done, int ms) {
    const auto end = std::chrono::steady_clock::now() + std::chrono::milliseconds(ms);
    while (std::chrono::steady_clock::now() < end) {
        if (done()) return true;
        std::this_thread::sleep_for(std::chrono::milliseconds(5));
    }
    return done();
}

}  // namespace

// ── The rule for a still game picture ────────────────────────────────────

TEST(CameraTick, NothingBeforeTheFirstPicture) {
    EXPECT_FALSE(VideoPipeline::camera_tick_due(false, true, 10'000'000, 0, 0, 60));
}

TEST(CameraTick, NothingWhileGameFramesCome) {
    // The last game frame is 16 ms old: it carried the camera.
    EXPECT_FALSE(VideoPipeline::camera_tick_due(true, true, 1'016'000, 1'000'000, 1'000'000, 60));
    EXPECT_FALSE(VideoPipeline::camera_tick_due(true, true, 1'090'000, 1'000'000, 1'000'000, 60));
}

TEST(CameraTick, AStillPictureIsDrawnAgainForANewCameraFrame) {
    // No game frame for 100 ms, and the last encode is a camera interval ago.
    EXPECT_TRUE(VideoPipeline::camera_tick_due(true, true, 1'100'000, 1'000'000, 1'000'000, 60));
    EXPECT_TRUE(VideoPipeline::camera_tick_due(true, true, 5'000'000, 1'000'000, 4'966'000, 60));
}

TEST(CameraTick, NothingWhenTheCameraHasNoNewFrame) {
    EXPECT_FALSE(VideoPipeline::camera_tick_due(true, false, 5'000'000, 1'000'000, 1'000'000, 60));
}

TEST(CameraTick, AtTheCameraRateNotFaster) {
    // 20 ms after the last encode: under the 33 ms of a 30 fps camera.
    EXPECT_FALSE(VideoPipeline::camera_tick_due(true, true, 5'000'000, 1'000'000, 4'980'000, 60));
    EXPECT_TRUE(VideoPipeline::camera_tick_due(true, true, 5'000'000, 1'000'000, 4'966'000, 60));
}

TEST(CameraTick, NotFasterThanTheOutputRate) {
    // The frame-rate ladder is at 15 fps: a tick every 66 ms at most.
    EXPECT_FALSE(VideoPipeline::camera_tick_due(true, true, 5'000'000, 1'000'000, 4'960'000, 15));
    EXPECT_TRUE(VideoPipeline::camera_tick_due(true, true, 5'000'000, 1'000'000, 4'933'000, 15));
}

// ── The test camera ──────────────────────────────────────────────────────

TEST(TestCamera, TheMiddleSquareIsTheKnownColour) {
    CameraFrame frame;
    frame.width = 1280;
    frame.height = 720;
    frame.nv12.assign(1280 * 720 * 3 / 2, 0);
    fill_test_camera_frame(frame, 7, 30, false);
    const uint8_t* y = frame.nv12.data();
    const uint8_t* uv = y + 1280 * 720;
    // The middle, and a point near each corner of the middle square.
    const uint32_t points[][2] = {{640, 360}, {300, 20}, {970, 20}, {300, 700}, {970, 700}};
    for (const auto& p : points) {
        EXPECT_EQ(y[p[1] * 1280 + p[0]], kTestCameraY);
        EXPECT_EQ(uv[(p[1] / 2) * 1280 + (p[0] & ~1u)], kTestCameraCb);
        EXPECT_EQ(uv[(p[1] / 2) * 1280 + (p[0] & ~1u) + 1], kTestCameraCr);
    }
    // The bands beside it are not that colour.
    EXPECT_NE(y[360 * 1280 + 100], kTestCameraY);
    EXPECT_FALSE(frame.has_test_face);
}

TEST(TestCamera, EveryFrameDiffersFromTheOneBefore) {
    CameraFrame a, b;
    for (CameraFrame* f : {&a, &b}) {
        f->width = 1280;
        f->height = 720;
        f->nv12.assign(1280 * 720 * 3 / 2, 0);
    }
    fill_test_camera_frame(a, 10, 30, false);
    fill_test_camera_frame(b, 11, 30, false);
    EXPECT_NE(a.nv12, b.nv12);
}

TEST(TestCamera, TheFaceIsDrawnWhereItsBoxSays) {
    CameraFrame frame;
    frame.width = 1280;
    frame.height = 720;
    frame.nv12.assign(1280 * 720 * 3 / 2, 0);
    const uint64_t n = 5 * 30;  // leaning left
    fill_test_camera_frame(frame, n, 30, true);
    ASSERT_TRUE(frame.has_test_face);
    const FaceBox box = test_camera_face(n, 30);
    EXPECT_FLOAT_EQ(frame.test_face.x, box.x);
    EXPECT_NEAR(box.x + box.width * 0.5f, 0.30f, 0.01f);
    // A cheek is skin: light, with the skin chroma. An eye is dark.
    const float cx = (box.x + box.width * 0.5f) * 1280;
    const float cy = (box.y + box.height * 0.5f) * 720;
    const float rx = box.width * 1280 * 0.5f;
    const float ry = box.height * 720 * 0.5f;
    const uint32_t cheek_x = static_cast<uint32_t>(cx + 0.5f * rx);
    const uint32_t cheek_y = static_cast<uint32_t>(cy + 0.15f * ry);
    EXPECT_GT(frame.nv12[cheek_y * 1280 + cheek_x], 150);
    EXPECT_EQ(frame.nv12[1280 * 720 + (cheek_y / 2) * 1280 + (cheek_x & ~1u)], 110);
    const uint32_t eye_x = static_cast<uint32_t>(cx + 0.42f * rx);
    const uint32_t eye_y = static_cast<uint32_t>(cy - 0.16f * ry);
    EXPECT_LT(frame.nv12[eye_y * 1280 + eye_x], 60);
}

TEST(TestCamera, DeliversFramesAndStops) {
    TestPatternCamera camera(640, 360, 30, false);
    std::atomic<int> frames{0};
    std::atomic<uint64_t> last_serial{0};
    ASSERT_TRUE(camera.start([&](std::shared_ptr<const CameraFrame> frame) {
        EXPECT_EQ(frame->width, 640u);
        EXPECT_EQ(frame->nv12.size(), 640u * 360u * 3u / 2u);
        last_serial = frame->serial;
        ++frames;
    }));
    EXPECT_TRUE(wait_for([&] { return frames.load() >= 5; }, 2000));
    camera.stop();
    const int at_stop = frames.load();
    std::this_thread::sleep_for(std::chrono::milliseconds(120));
    EXPECT_EQ(frames.load(), at_stop);
    // The serial goes up by one per frame. A thread that was held skips
    // serials and never repeats one.
    EXPECT_GE(last_serial.load(), static_cast<uint64_t>(at_stop));
}

TEST(CameraFramePool, ABufferComesBackWhenItsFrameIsLetGo) {
    CameraFramePool pool;
    const uint8_t* first = nullptr;
    {
        auto frame = pool.take(320, 180);
        first = frame->nv12.data();
    }
    auto again = pool.take(320, 180);
    EXPECT_EQ(again->nv12.data(), first);
    // A frame that is still held is not given out twice.
    auto other = pool.take(320, 180);
    EXPECT_NE(other->nv12.data(), again->nv12.data());
}

// ── The list of cameras ──────────────────────────────────────────────────

namespace {
void set_test_camera_env(const char* value) {
#ifdef _WIN32
    SetEnvironmentVariableA("MELLO_TEST_CAMERA", value);
#else
    if (value) setenv("MELLO_TEST_CAMERA", value, 1);
    else unsetenv("MELLO_TEST_CAMERA");
#endif
}
}  // namespace

TEST(CameraDevices, WithTheTestCameraSetTheListIsTheTestCameraAlone) {
    set_test_camera_env("1");
    const std::vector<CameraDevice> devices = enumerate_cameras();
    std::unique_ptr<CameraSource> source = create_camera_source("");
    set_test_camera_env(nullptr);
    ASSERT_EQ(devices.size(), 1u);
    EXPECT_EQ(devices[0].id, kTestCameraId);
    EXPECT_FALSE(devices[0].name.empty());
    // The first camera is then the test camera too: a gate never opens a
    // real one.
    ASSERT_NE(source, nullptr);
    EXPECT_STREQ(source->backend_name(), "test-pattern");
}

TEST(CameraDevices, TheListOfTheOsIsReadAndEveryCameraHasAnIdAndAName) {
    // Reads the list only. It opens no camera: a test must not turn a
    // camera light on.
    set_test_camera_env(nullptr);
    for (const CameraDevice& device : enumerate_cameras()) {
        EXPECT_FALSE(device.id.empty());
        EXPECT_FALSE(device.name.empty());
        EXPECT_NE(device.id, kTestCameraId);
    }
}

#ifdef __APPLE__
// The cheap reader of macOS (CoreMediaIO) takes a raw format of each camera.
// A camera it finds none for is read by a capture session, which costs some
// 200 MB. The built-in camera of a Mac gives raw NV12, so it must never
// take that road: the first version of the format choice asked for a
// property that the cameras of a Mac do not have, found no format, and
// every camera took it. Reads the properties only: no camera opens.
TEST(CameraDevices, CoreMediaIoFindsARawFormatForTheCamerasOfThisMac) {
    set_test_camera_env(nullptr);
    for (const CameraDevice& device : enumerate_cameras()) {
        CameraFormatChoice choice;
        const bool found = cmio_camera_format(device.id, &choice);
        std::printf("camera \"%s\": %s", device.name.c_str(), found ? "" : "no raw format\n");
        if (found) std::printf("%dx%d at %.0f fps\n", choice.width, choice.height, choice.rate);
        if (device.name.find("FaceTime") != std::string::npos) {
            EXPECT_TRUE(found) << "the built-in camera has raw formats";
        }
        if (!found) continue;
        EXPECT_GE(choice.height, 480);
        EXPECT_LE(choice.height, 1080) << "a smaller format is there on every camera we know";
        EXPECT_GE(choice.rate, 23.9);
        EXPECT_LE(choice.rate, 30.1);
    }
}
#endif

// ── The preview picture ──────────────────────────────────────────────────

TEST(CameraPreview, TheMiddleIsTheCameraColourAndTheCornersAreClear) {
    CameraFrame frame;
    frame.width = 960;
    frame.height = 540;
    frame.nv12.assign(960 * 540 * 3 / 2, 0);
    fill_test_camera_frame(frame, 0, 30, false);
    const uint32_t side = 64;
    std::vector<uint8_t> rgba(side * side * 4, 0xAB);
    render_camera_preview(frame, CameraCrop{}, side, true, rgba.data());
    // The test camera's flat colour is about RGB 230, 120, 40.
    const uint8_t* middle = &rgba[(32 * side + 32) * 4];
    EXPECT_NEAR(middle[0], 231, 3);
    EXPECT_NEAR(middle[1], 119, 3);
    EXPECT_NEAR(middle[2], 40, 3);
    EXPECT_EQ(middle[3], 255);
    // The four corners are cut: fully clear.
    for (uint32_t corner : {0u, side - 1, (side - 1) * side, side * side - 1}) {
        EXPECT_EQ(rgba[corner * 4 + 3], 0) << corner;
    }
    // The middle of each side is inside the octagon.
    EXPECT_EQ(rgba[(0 * side + 32) * 4 + 3], 255);
    EXPECT_EQ(rgba[(32 * side + 0) * 4 + 3], 255);
}

TEST(CameraPreview, MirrorFlipsLeftAndRight) {
    // Dark on the left half of the picture, light on the right half.
    CameraFrame frame;
    frame.width = 320;
    frame.height = 180;
    frame.nv12.assign(320 * 180 * 3 / 2, 128);
    for (uint32_t y = 0; y < 180; ++y) {
        for (uint32_t x = 0; x < 320; ++x) frame.nv12[y * 320 + x] = x < 160 ? 40 : 220;
    }
    const uint32_t side = 32;
    std::vector<uint8_t> plain(side * side * 4), mirrored(side * side * 4);
    render_camera_preview(frame, CameraCrop{}, side, false, plain.data());
    render_camera_preview(frame, CameraCrop{}, side, true, mirrored.data());
    const size_t left = (16 * side + 4) * 4;
    const size_t right = (16 * side + 27) * 4;
    EXPECT_LT(plain[left], 80);
    EXPECT_GT(plain[right], 180);
    EXPECT_GT(mirrored[left], 180);
    EXPECT_LT(mirrored[right], 80);
}

// ── The C API ────────────────────────────────────────────────────────────

namespace {
void select_test_audio_backend() {
#ifdef _WIN32
    SetEnvironmentVariableA("MELLO_AUDIO_BACKEND", "test");
#else
    setenv("MELLO_AUDIO_BACKEND", "test", 1);
#endif
}
}  // namespace

TEST(CameraApi, ListOpenPreviewClose) {
    select_test_audio_backend();
    set_test_camera_env("flat");
    MelloContext* ctx = mello_init();
    ASSERT_NE(ctx, nullptr);

    MelloDevice devices[4]{};
    const int count = mello_camera_list(ctx, devices, 4);
    ASSERT_EQ(count, 1);
    EXPECT_STREQ(devices[0].id, kTestCameraId);
    EXPECT_TRUE(devices[0].is_default);
    mello_free_device_list(devices, count);

    const uint32_t side = 48;
    std::vector<uint8_t> rgba(side * side * 4, 0);
    uint64_t serial = 0;
    EXPECT_EQ(mello_camera_state(ctx), MELLO_CAMERA_CLOSED);
    EXPECT_EQ(mello_camera_preview(ctx, side, true, rgba.data(), &serial), 0);

    ASSERT_EQ(mello_camera_open(ctx, nullptr), MELLO_OK);
    EXPECT_EQ(mello_camera_state(ctx), MELLO_CAMERA_OPEN);
    ASSERT_TRUE(wait_for([&] { return mello_camera_preview(ctx, side, true, rgba.data(), &serial) == 1; }, 2000));
    EXPECT_GT(serial, 0u);
    EXPECT_EQ(rgba[(24 * side + 24) * 4 + 3], 255);
    EXPECT_NEAR(rgba[(24 * side + 24) * 4], 231, 3);

    // Head following off and on again, on an open camera: the picture goes on.
    mello_camera_set_follow_head(ctx, false);
    mello_camera_set_follow_head(ctx, true);
    uint64_t before = serial;
    ASSERT_TRUE(wait_for([&] { return mello_camera_preview(ctx, side, true, rgba.data(), &serial) == 1; }, 2000));
    EXPECT_GT(serial, before);

    mello_camera_close(ctx);
    EXPECT_EQ(mello_camera_state(ctx), MELLO_CAMERA_CLOSED);
    uint64_t none = 0;
    EXPECT_EQ(mello_camera_preview(ctx, side, true, rgba.data(), &none), 0);

    // A stream that does not exist takes no camera.
    EXPECT_EQ(mello_stream_set_camera(nullptr, true, MELLO_CAMERA_TOP_RIGHT, MELLO_CAMERA_MEDIUM),
              MELLO_ERROR_INVALID_PARAM);
    mello_destroy(ctx);
    set_test_camera_env(nullptr);
}

// ── The camera feed ──────────────────────────────────────────────────────

TEST(CameraFeed, ClosedHasNoPicture) {
    CameraFeed feed;
    CameraFeed::View view;
    EXPECT_EQ(feed.state(), CameraState::Closed);
    EXPECT_FALSE(feed.view(now_us(), view));
    EXPECT_EQ(feed.frame_serial(), 0u);
}

TEST(CameraFeed, OpenGivesTheLatestFrameAndCloseTakesItAway) {
    CameraFeed feed;
    feed.set_follow_head(false);
    ASSERT_TRUE(feed.open_source(std::make_unique<TestPatternCamera>(640, 360, 30, false)));
    EXPECT_EQ(feed.state(), CameraState::Open);
    ASSERT_TRUE(wait_for([&] { return feed.frame_serial() >= 3; }, 2000));
    CameraFeed::View view;
    ASSERT_TRUE(feed.view(now_us(), view));
    EXPECT_EQ(view.frame->width, 640u);
    // Head following is off: the middle square.
    EXPECT_FLOAT_EQ(view.crop.cx, 0.5f);
    EXPECT_FLOAT_EQ(view.crop.side, 1.0f);
    feed.close();
    EXPECT_EQ(feed.state(), CameraState::Closed);
    EXPECT_FALSE(feed.view(now_us(), view));
}

TEST(CameraFeed, ACameraThatStopsGivingFramesIsNotShown) {
    CameraFeed feed;
    feed.set_follow_head(false);
    ASSERT_TRUE(feed.open_source(std::make_unique<TestPatternCamera>(640, 360, 30, false)));
    ASSERT_TRUE(wait_for([&] { return feed.frame_serial() >= 1; }, 2000));
    CameraFeed::View view;
    // Seen from two seconds later, the last frame is too old to show.
    EXPECT_FALSE(feed.view(now_us() + 2'000'000, view));
    EXPECT_EQ(feed.state(), CameraState::Failed);
    // Its frames still come, so it is shown again.
    EXPECT_TRUE(feed.view(now_us(), view));
    EXPECT_EQ(feed.state(), CameraState::Open);
}

TEST(CameraFeed, TheTestFaceMovesTheCropWithHeadFollowingOn) {
    CameraFeed feed;  // head following is on by default
    ASSERT_TRUE(feed.open_source(std::make_unique<TestPatternCamera>(640, 360, 30, true)));
    // The face sits in the middle for three seconds. After the one second
    // hold the crop closes in on it: a face height of 0.30 gives a crop of
    // 0.75 of the picture height.
    CameraFeed::View view;
    EXPECT_TRUE(wait_for(
        [&] { return feed.view(now_us(), view) && view.crop.side < 0.80f; }, 3500));
    EXPECT_GT(feed.detections(), 0u);
    feed.set_follow_head(false);
    ASSERT_TRUE(feed.view(now_us(), view));
    EXPECT_FLOAT_EQ(view.crop.side, 1.0f);
}

TEST(CameraFeed, NoCameraToOpenIsAFailureNotACrash) {
    CameraFeed feed;
    EXPECT_FALSE(feed.open_source(nullptr));
    CameraFeed::View view;
    EXPECT_FALSE(feed.view(now_us(), view));
}

// ── The face detector of the OS ──────────────────────────────────────────

// The OS detector finds the test camera's face, where the test camera says
// it is. This is what lets a gate on Windows run head following through the
// real detector with no person in front of a camera.
TEST(FaceDetector, TheOsDetectorFindsTheTestCameraFace) {
    if (std::getenv("CI")) GTEST_SKIP() << "needs the face detector of a desktop Windows or macOS";
    std::unique_ptr<FaceDetector> detector = create_face_detector();
    if (!detector) GTEST_SKIP() << "this OS has no face detector";
    CameraFrame frame;
    frame.width = 1280;
    frame.height = 720;
    frame.nv12.assign(1280 * 720 * 3 / 2, 0);
    std::vector<FaceBox> faces;
    int found = 0;
    const int kFrames = 34;  // one per half second of the 17 s path
    for (int i = 0; i < kFrames; ++i) {
        const uint64_t n = static_cast<uint64_t>(i) * 15;
        fill_test_camera_frame(frame, n, 30, true);
        frame.capture_us = 1'000'000 + n * 33'333;
        frame.serial = n + 1;
        ASSERT_TRUE(detector->detect(frame, faces)) << "detection " << i;
        if (faces.empty()) continue;
        ++found;
        const FaceBox& got = faces.front();
        const FaceBox& want = frame.test_face;
        // The middle to 10 % of the picture height (the tracker's box is a
        // little behind a face that moves fast), the height to 25 %.
        EXPECT_NEAR((got.x + got.width * 0.5f) * 16.0f / 9.0f, (want.x + want.width * 0.5f) * 16.0f / 9.0f, 0.10f);
        EXPECT_NEAR(got.y + got.height * 0.5f, want.y + want.height * 0.5f, 0.10f);
        EXPECT_NEAR(got.height / want.height, 1.0f, 0.25f);
    }
#ifdef __APPLE__
    // Vision is made for real faces: it finds the drawn one in about three
    // of four frames (25 of 34, measured 2026-12-13). Head following holds
    // a face for 3 s, so a gate still follows the test face.
    const int needed = kFrames * 6 / 10;
#else
    const int needed = kFrames * 9 / 10;
#endif
    EXPECT_GE(found, needed) << "the detector found the face in " << found << " of " << kFrames;
}

#ifdef _WIN32
// Windows' face detector runs on an ONNX runtime of its own (System32),
// and the voice detector runs on the one m3llo ships. Both are named
// onnxruntime.dll. In the client the voice detector starts first, with the
// app: the face detector must then still find the face, and the voice
// detector must still run after it.
TEST(FaceDetector, WorksBesideTheVoiceDetectorInOneProcess) {
    if (std::getenv("CI")) GTEST_SKIP() << "needs the face detector of a desktop Windows or macOS";
    std::string model(__FILE__);
    model = model.substr(0, model.find_last_of("/\\")) + "/../models/silero_vad.onnx";
    mello::audio::VoiceActivityDetector vad;
    ASSERT_TRUE(vad.initialize(model)) << "the voice detector did not start";
    std::vector<int16_t> silence(48000 / 5, 0);
    EXPECT_GT(vad.feed(silence.data(), static_cast<int>(silence.size())), 0);

    std::unique_ptr<FaceDetector> detector = create_face_detector();
    if (!detector) GTEST_SKIP() << "this OS has no face detector";
    CameraFrame frame;
    frame.width = 960;
    frame.height = 540;
    frame.nv12.assign(960 * 540 * 3 / 2, 0);
    std::vector<FaceBox> faces;
    int found = 0;
    for (int i = 0; i < 6; ++i) {
        fill_test_camera_frame(frame, static_cast<uint64_t>(i) * 15, 30, true);
        frame.capture_us = 1'000'000 + static_cast<uint64_t>(i) * 500'000;
        frame.serial = static_cast<uint64_t>(i) + 1;
        ASSERT_TRUE(detector->detect(frame, faces)) << "detection " << i;
        if (!faces.empty()) ++found;
    }
    EXPECT_GE(found, 5);

    // The voice detector still runs, beside it and after it.
    EXPECT_GT(vad.feed(silence.data(), static_cast<int>(silence.size())), 0);
    detector.reset();
    EXPECT_GT(vad.feed(silence.data(), static_cast<int>(silence.size())), 0);
    vad.shutdown();
}
#endif

TEST(FaceDetector, TheSmallCopyKeepsTheAspectAndIsAtMost320Wide) {
    CameraFrame frame;
    frame.width = 1280;
    frame.height = 720;
    frame.nv12.assign(1280 * 720 * 3 / 2, 100);
    std::vector<uint8_t> luma;
    uint32_t w = 0, h = 0;
    downscale_luma(frame, FaceDetector::kDetectWidth, luma, w, h);
    EXPECT_EQ(w, 320u);
    EXPECT_EQ(h, 180u);
    ASSERT_EQ(luma.size(), 320u * 180u);
    EXPECT_EQ(luma[0], 100);
    EXPECT_EQ(luma.back(), 100);
    // A camera that is already small is not made larger.
    frame.width = 160;
    frame.height = 120;
    frame.nv12.assign(160 * 120 * 3 / 2, 7);
    downscale_luma(frame, FaceDetector::kDetectWidth, luma, w, h);
    EXPECT_EQ(w, 160u);
    EXPECT_EQ(h, 120u);
}

// ── The camera in an encoded frame (GPU) ─────────────────────────────────

#if defined(_WIN32) || defined(__APPLE__)

using namespace facecam_test;

namespace {

// BT.709 studio range Y, Cb, Cr to R, G, B.
void yuv_to_rgb(uint8_t y, uint8_t cb, uint8_t cr, int rgb[3]) {
    const double yy = (y - 16.0) / 219.0;
    const double pb = (cb - 128.0) / 224.0;
    const double pr = (cr - 128.0) / 224.0;
    const double r = yy + 1.5748 * pr;
    const double b = yy + 1.8556 * pb;
    const double g = (yy - 0.2126 * r - 0.0722 * b) / 0.7152;
    rgb[0] = static_cast<int>(std::clamp(r, 0.0, 1.0) * 255.0 + 0.5);
    rgb[1] = static_cast<int>(std::clamp(g, 0.0, 1.0) * 255.0 + 0.5);
    rgb[2] = static_cast<int>(std::clamp(b, 0.0, 1.0) * 255.0 + 0.5);
}

bool near_colour(const uint8_t* rgba, const int rgb[3], int tolerance) {
    return std::abs(rgba[0] - rgb[0]) <= tolerance && std::abs(rgba[1] - rgb[1]) <= tolerance &&
           std::abs(rgba[2] - rgb[2]) <= tolerance;
}

// The game picture's colour (BGRA 0xFF2A5A8C): red 0x2A, green 0x5A, blue 0x8C.
constexpr uint32_t kGameBgra = 0xFF2A5A8C;
const int kGameRgb[3] = {0x2A, 0x5A, 0x8C};

class CameraPipelineTest : public ::testing::Test {
protected:
    void SetUp() override {
        if (std::getenv("CI")) GTEST_SKIP() << "hardware-dependent test skipped under CI";
        control = std::make_shared<SyntheticControl>();
        auto manager = make_synthetic_manager(1280, 720, kGameBgra, control);
        if (!manager) GTEST_SKIP() << "No graphics device available";
        if (!viewer.init_device() || !viewer.encoder_available()) {
            GTEST_SKIP() << "No hardware encoder available";
        }
        host.set_capture_manager_for_test(std::move(manager));
        PipelineConfig config{};
        config.width = 1280;
        config.height = 720;
        config.fps = 60;
        config.bitrate_kbps = 8000;
        CaptureSourceDesc desc{};
        desc.mode = CaptureMode::Monitor;
        desc.monitor_index = 0;
        ASSERT_TRUE(host.start_host(desc, config, packets.callback()));
        host.get_host_resolution(width, height);
        feed = std::make_shared<CameraFeed>();
        feed->set_follow_head(false);
    }

    void TearDown() override {
        host.set_camera(nullptr);
        if (feed) feed->close();
        host.stop_host();
    }

    void open_camera() {
        ASSERT_TRUE(feed->open_source(std::make_unique<TestPatternCamera>(1280, 720, 30, false)));
        ASSERT_TRUE(wait_for([&] { return feed->frame_serial() >= 1; }, 2000));
    }

    // The newest picture the viewers would see: a fresh keyframe, decoded.
    Rgba latest_picture() {
        host.request_keyframe();
#ifdef __APPLE__
        // A macOS host has no idle keepalive: a still game picture with no
        // camera gives no picture to carry the keyframe. One game frame.
        if (!control->moving.load()) control->poke.store(true);
#endif
        std::this_thread::sleep_for(std::chrono::milliseconds(500));
        return decode_last_picture(viewer, packets.group(), width, height);
    }

    VideoPipeline::HostTelemetry telemetry() {
        VideoPipeline::HostTelemetry t;
        host.get_host_telemetry(t);
        return t;
    }

    // The middle of the camera square for `placement`, and a point of the
    // game picture well away from every camera spot.
    void expect_camera_at(const Rgba& picture, CameraPlacement placement, bool camera_there) {
        ASSERT_FALSE(picture.pixels.empty()) << "no picture decoded";
        ASSERT_EQ(picture.width, width);
        const PixelRect r = camera_rect({0, 0, width, height}, placement);
        int camera_rgb[3];
        yuv_to_rgb(kTestCameraY, kTestCameraCb, kTestCameraCr, camera_rgb);
        const uint8_t* middle = picture.at(r.x + r.width / 2, r.y + r.height / 2);
        if (camera_there) {
            EXPECT_TRUE(near_colour(middle, camera_rgb, 14))
                << "camera middle is " << int(middle[0]) << "," << int(middle[1]) << "," << int(middle[2]);
            // A cut corner of the square shows the game, not the camera.
            const uint8_t* corner = picture.at(r.x + 3, r.y + 3);
            EXPECT_TRUE(near_colour(corner, kGameRgb, 14))
                << "corner is " << int(corner[0]) << "," << int(corner[1]) << "," << int(corner[2]);
        } else {
            EXPECT_TRUE(near_colour(middle, kGameRgb, 14))
                << "the spot is " << int(middle[0]) << "," << int(middle[1]) << "," << int(middle[2]);
        }
        // The upper middle of the game picture is the game in every case.
        const uint8_t* game = picture.at(width / 2, height / 4);
        EXPECT_TRUE(near_colour(game, kGameRgb, 14));
    }

    std::shared_ptr<SyntheticControl> control;
    VideoPipeline host;
    VideoPipeline viewer;
    PacketLog packets;
    std::shared_ptr<CameraFeed> feed;
    uint32_t width = 0;
    uint32_t height = 0;
};

}  // namespace

TEST_F(CameraPipelineTest, TheCameraIsInTheEncodedPictureAtItsSpot) {
    open_camera();
    host.set_camera(feed);
    ASSERT_TRUE(wait_for([&] { return telemetry().camera_frames > 10; }, 3000));
    expect_camera_at(latest_picture(), {CameraSpot::TopRight, CameraSize::Medium}, true);

    // Another spot and size: the camera moves there and leaves the old spot.
    host.set_camera_placement({CameraSpot::BottomLeft, CameraSize::Large});
    std::this_thread::sleep_for(std::chrono::milliseconds(200));
    const Rgba moved = latest_picture();
    expect_camera_at(moved, {CameraSpot::BottomLeft, CameraSize::Large}, true);
    expect_camera_at(moved, {CameraSpot::TopRight, CameraSize::Small}, false);
}

TEST_F(CameraPipelineTest, WithNoCameraThePictureIsTheGameAlone) {
    ASSERT_TRUE(wait_for([&] { return packets.count() > 10; }, 3000));
    expect_camera_at(latest_picture(), {CameraSpot::TopRight, CameraSize::Medium}, false);
    EXPECT_EQ(telemetry().camera_frames, 0u);
}

TEST_F(CameraPipelineTest, ACameraThatClosesLeavesTheStreamRunning) {
    open_camera();
    host.set_camera(feed);
    ASSERT_TRUE(wait_for([&] { return telemetry().camera_frames > 10; }, 3000));
    // The camera goes away under the stream (unplugged): the feed is still
    // set, and has no frame.
    feed->close();
    const uint64_t before = packets.count();
    ASSERT_TRUE(wait_for([&] { return packets.count() > before + 30; }, 3000));
    expect_camera_at(latest_picture(), {CameraSpot::TopRight, CameraSize::Medium}, false);
}

TEST_F(CameraPipelineTest, AStillGamePictureKeepsTheCameraMoving) {
    open_camera();
    host.set_camera(feed);
    ASSERT_TRUE(wait_for([&] { return telemetry().camera_frames > 10; }, 3000));

    // The game stands still: the capture gives no frame.
    control->moving.store(false);
    std::this_thread::sleep_for(std::chrono::milliseconds(500));
    const uint64_t frames0 = control->frames.load();
    const VideoPipeline::HostTelemetry t0 = telemetry();
    const uint64_t packets0 = packets.count();
    std::this_thread::sleep_for(std::chrono::seconds(2));
    const VideoPipeline::HostTelemetry t1 = telemetry();
    EXPECT_EQ(control->frames.load(), frames0) << "the capture must give no frame in this test";
    // About 30 pictures per second, each one with a new camera frame. The
    // idle keepalive alone gives 2 per second.
    const uint64_t ticks = t1.camera_tick_frames - t0.camera_tick_frames;
    EXPECT_GE(ticks, 50u);
    EXPECT_LE(ticks, 66u);
    EXPECT_GE(packets.count() - packets0, 50u);
    expect_camera_at(latest_picture(), {CameraSpot::TopRight, CameraSize::Medium}, true);
}

TEST_F(CameraPipelineTest, FacecamTurnedOnAndOffOverAStillGamePicture) {
    ASSERT_TRUE(wait_for([&] { return packets.count() > 10; }, 3000));
    control->moving.store(false);
    std::this_thread::sleep_for(std::chrono::milliseconds(500));

    // On: the camera comes into the still picture with no game frame.
    open_camera();
    host.set_camera(feed);
#ifdef __APPLE__
    // macOS: a host with no camera keeps no copy of the game picture, so
    // the first camera comes with the next game frame. From then on the
    // still picture is drawn again for each camera frame, as on Windows.
    std::this_thread::sleep_for(std::chrono::milliseconds(200));
    EXPECT_EQ(telemetry().camera_tick_frames, 0u);
    control->poke.store(true);
#endif
    ASSERT_TRUE(wait_for([&] { return telemetry().camera_tick_frames > 10; }, 3000));
    expect_camera_at(latest_picture(), {CameraSpot::TopRight, CameraSize::Medium}, true);

    // Off: the camera leaves the still picture, and the ticks stop.
    host.set_camera(nullptr);
    std::this_thread::sleep_for(std::chrono::milliseconds(300));
    const uint64_t ticks = telemetry().camera_tick_frames;
    expect_camera_at(latest_picture(), {CameraSpot::TopRight, CameraSize::Medium}, false);
    std::this_thread::sleep_for(std::chrono::milliseconds(500));
    EXPECT_EQ(telemetry().camera_tick_frames, ticks);
}

TEST_F(CameraPipelineTest, AMovingGameKeepsItsFrameRateWithTheCamera) {
    ASSERT_TRUE(wait_for([&] { return packets.count() > 30; }, 3000));
    const auto rate = [&] {
        const uint64_t before = packets.count();
        std::this_thread::sleep_for(std::chrono::seconds(2));
        return static_cast<double>(packets.count() - before) / 2.0;
    };
    const double without = rate();
    open_camera();
    host.set_camera(feed);
    ASSERT_TRUE(wait_for([&] { return telemetry().camera_frames > 10; }, 3000));
    const double with = rate();
    EXPECT_GE(with, without * 0.95) << "without " << without << " fps, with " << with << " fps";
    // No extra pictures either: the camera rides on the game frames.
    EXPECT_LE(with, without * 1.05);
    EXPECT_EQ(telemetry().camera_tick_frames, 0u);
}

#ifdef __APPLE__
// The macOS draw by itself: the camera picture keeps its top at the top and
// its left at the left, and lands on the camera square. (The scaler of the
// camera counts rows from the bottom; a wrong sign there shows a camera
// that stands on its head.)
TEST(MacCameraComposer, TheCameraPictureIsUprightAndAtItsSpot) {
    const uint32_t w = 1280, h = 720;
    CVPixelBufferRef source = nullptr;
    const void* keys[] = {kCVPixelBufferIOSurfacePropertiesKey};
    CFDictionaryRef empty = CFDictionaryCreate(kCFAllocatorDefault, nullptr, nullptr, 0,
                                               &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
    const void* values[] = {empty};
    CFDictionaryRef attributes = CFDictionaryCreate(kCFAllocatorDefault, keys, values, 1,
                                                    &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
    ASSERT_EQ(CVPixelBufferCreate(kCFAllocatorDefault, w, h, kCVPixelFormatType_32BGRA, attributes, &source),
              kCVReturnSuccess);
    CFRelease(attributes);
    CFRelease(empty);
    CVPixelBufferLockBaseAddress(source, 0);
    std::memset(CVPixelBufferGetBaseAddress(source), 0x40, CVPixelBufferGetDataSize(source));
    CVPixelBufferUnlockBaseAddress(source, 0);

    // A camera picture of four fields: each quarter has its own luma.
    CameraFrame frame;
    frame.width = 960;
    frame.height = 540;
    frame.serial = 1;
    frame.nv12.assign(960 * 540 * 3 / 2, 128);
    const uint8_t kTopLeft = 220, kTopRight = 170, kBottomLeft = 110, kBottomRight = 50;
    for (uint32_t y = 0; y < 540; ++y) {
        for (uint32_t x = 0; x < 960; ++x) {
            frame.nv12[y * 960 + x] = y < 270 ? (x < 480 ? kTopLeft : kTopRight) : (x < 480 ? kBottomLeft : kBottomRight);
        }
    }

    MacCameraComposer composer;
    MacCameraComposer::Camera camera;
    camera.frame = &frame;
    camera.placement = {CameraSpot::BottomLeft, CameraSize::Large};
    const MacCameraComposer::Result made = composer.compose(source, w, h, &camera);
    ASSERT_NE(made.picture, nullptr);
    EXPECT_TRUE(made.camera_drawn);
    EXPECT_TRUE(composer.last_has_camera());

    const PixelRect r = camera_rect({0, 0, w, h}, camera.placement);
    ASSERT_GT(r.width, 0u);
    CVPixelBufferLockBaseAddress(made.picture, kCVPixelBufferLock_ReadOnly);
    const uint8_t* luma = static_cast<const uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(made.picture, 0));
    const size_t stride = CVPixelBufferGetBytesPerRowOfPlane(made.picture, 0);
    const auto at = [&](uint32_t fx, uint32_t fy) {
        // A point of the square, in thirds of its side, away from the cut corners.
        return luma[(r.y + r.height * fy / 6) * stride + r.x + r.width * fx / 6];
    };
    EXPECT_NEAR(at(2, 2), kTopLeft, 3);
    EXPECT_NEAR(at(4, 2), kTopRight, 3);
    EXPECT_NEAR(at(2, 4), kBottomLeft, 3);
    EXPECT_NEAR(at(4, 4), kBottomRight, 3);
    const uint8_t game = luma[(h / 4) * stride + w / 2];
    CVPixelBufferUnlockBaseAddress(made.picture, kCVPixelBufferLock_ReadOnly);

    // A crop off the middle, as head following gives: the square shows the
    // part of the camera picture round the crop's middle, not its mirror.
    for (uint32_t y = 0; y < 540; ++y) {
        for (uint32_t x = 0; x < 960; ++x) {
            frame.nv12[y * 960 + x] = static_cast<uint8_t>(40.0 + 100.0 * y / 540.0 + 60.0 * x / 960.0);
        }
    }
    frame.serial = 2;
    camera.crop = {0.35f, 0.30f, 0.40f};
    const MacCameraComposer::Result moved = composer.compose(source, w, h, &camera);
    ASSERT_NE(moved.picture, nullptr);
    CVPixelBufferLockBaseAddress(moved.picture, kCVPixelBufferLock_ReadOnly);
    const uint8_t* luma3 = static_cast<const uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(moved.picture, 0));
    const size_t stride3 = CVPixelBufferGetBytesPerRowOfPlane(moved.picture, 0);
    const auto in_square = [&](double fx, double fy) {
        return luma3[(r.y + static_cast<uint32_t>(r.height * fy)) * stride3 + r.x +
                     static_cast<uint32_t>(r.width * fx)];
    };
    // The middle of the square is the middle of the crop: 40 + 100 * 0.30 + 60 * 0.35.
    EXPECT_NEAR(in_square(0.5, 0.5), 91, 3);
    // A quarter up from the middle: 0.10 of the camera height higher.
    EXPECT_NEAR(in_square(0.5, 0.25), 81, 3);
    // A quarter left of the middle: 0.10 of the camera height to the left
    // (0.05625 of its width).
    EXPECT_NEAR(in_square(0.25, 0.5), 88, 3);
    CVPixelBufferUnlockBaseAddress(moved.picture, kCVPixelBufferLock_ReadOnly);
    CVPixelBufferRelease(moved.picture);

    // The still picture again with no camera: the game is back at the spot.
    const MacCameraComposer::Result cleared = composer.recompose(nullptr);
    ASSERT_NE(cleared.picture, nullptr);
    EXPECT_FALSE(cleared.camera_drawn);
    CVPixelBufferLockBaseAddress(cleared.picture, kCVPixelBufferLock_ReadOnly);
    const uint8_t* luma2 = static_cast<const uint8_t*>(CVPixelBufferGetBaseAddressOfPlane(cleared.picture, 0));
    const size_t stride2 = CVPixelBufferGetBytesPerRowOfPlane(cleared.picture, 0);
    EXPECT_NEAR(luma2[(r.y + r.height / 2) * stride2 + r.x + r.width / 2], game, 1);
    CVPixelBufferUnlockBaseAddress(cleared.picture, kCVPixelBufferLock_ReadOnly);

    CVPixelBufferRelease(cleared.picture);
    CVPixelBufferRelease(made.picture);
    CVPixelBufferRelease(source);
}

// Facecam on and off must not change the colours of the game: with a camera
// the picture goes through a scaler of ours, with none the encoder scales.
TEST_F(CameraPipelineTest, TheGameKeepsItsColoursWhenTheCameraComesAndGoes) {
    ASSERT_TRUE(wait_for([&] { return packets.count() > 10; }, 3000));
    const Rgba without = latest_picture();
    open_camera();
    host.set_camera(feed);
    ASSERT_TRUE(wait_for([&] { return telemetry().camera_frames > 10; }, 3000));
    const Rgba with = latest_picture();
    ASSERT_FALSE(without.pixels.empty());
    ASSERT_FALSE(with.pixels.empty());
    const uint8_t* a = without.at(width / 2, height / 4);
    const uint8_t* b = with.at(width / 2, height / 4);
    for (int c = 0; c < 3; ++c) {
        EXPECT_NEAR(int(a[c]), int(b[c]), 3) << "channel " << c;
    }
}

// Twice more on and off over a still picture: once a camera was in the
// stream, the host holds the game picture and needs no game frame.
TEST_F(CameraPipelineTest, FacecamComesBackOverAStillPictureWithNoGameFrame) {
    open_camera();
    host.set_camera(feed);
    ASSERT_TRUE(wait_for([&] { return telemetry().camera_frames > 10; }, 3000));
    control->moving.store(false);
    std::this_thread::sleep_for(std::chrono::milliseconds(400));
    host.set_camera(nullptr);
    std::this_thread::sleep_for(std::chrono::milliseconds(300));
    const uint64_t frames = control->frames.load();
    const uint64_t ticks = telemetry().camera_tick_frames;
    host.set_camera(feed);
    ASSERT_TRUE(wait_for([&] { return telemetry().camera_tick_frames > ticks + 10; }, 3000));
    EXPECT_EQ(control->frames.load(), frames) << "no game frame was needed";
}
#endif

#endif  // _WIN32 or macOS
