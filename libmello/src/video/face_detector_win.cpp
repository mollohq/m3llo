#ifdef _WIN32
// The face detector on Windows: Windows.Media.FaceAnalysis.FaceTracker, a
// part of Windows 10 and later. No model ships with m3llo.
//
// The detector reads a small copy of the camera frame (FaceDetector::
// kDetectWidth wide) as a SoftwareBitmap. It gives face boxes and nothing
// else: it does not say whose face it is. The boxes go back to the caller
// and are not kept here.
//
// Threads: made, used and freed on the face tracker's thread. The first use
// puts that thread in a multithreaded WinRT apartment.

#include "camera_feed.hpp"

#include "../util/log.hpp"

#include <unknwn.h>

#include <winrt/Windows.Foundation.h>
#include <winrt/Windows.Foundation.Collections.h>
#include <winrt/Windows.Graphics.Imaging.h>
#include <winrt/Windows.Media.h>
#include <winrt/Windows.Media.FaceAnalysis.h>

#include <chrono>
#include <cstring>

namespace mello::video {

namespace {

constexpr const char* TAG = "video/camera";

// The raw bytes of a locked bitmap buffer (MemoryBuffer.h in the SDK).
struct __declspec(uuid("5b0d3235-4dba-4d44-865e-8f1d0e4fd04d")) __declspec(novtable)
    IMemoryBufferByteAccess : ::IUnknown {
    virtual HRESULT __stdcall GetBuffer(uint8_t** value, uint32_t* capacity) = 0;
};

using winrt::Windows::Graphics::Imaging::BitmapBuffer;
using winrt::Windows::Graphics::Imaging::BitmapBufferAccessMode;
using winrt::Windows::Graphics::Imaging::BitmapPixelFormat;
using winrt::Windows::Graphics::Imaging::BitmapPlaneDescription;
using winrt::Windows::Graphics::Imaging::SoftwareBitmap;
// Not `FaceTracker`: that is the name of this library's tracker thread.
using WinrtFaceTracker = winrt::Windows::Media::FaceAnalysis::FaceTracker;
using winrt::Windows::Media::VideoFrame;

class WinFaceDetector final : public FaceDetector {
public:
    WinFaceDetector(WinrtFaceTracker tracker, BitmapPixelFormat format)
        : tracker_(std::move(tracker)), format_(format) {}

    ~WinFaceDetector() override {
        tracker_ = nullptr;
        if (apartment_) winrt::uninit_apartment();
    }

    void owns_apartment() { apartment_ = true; }

    bool detect(const CameraFrame& frame, std::vector<FaceBox>& out) override {
        out.clear();
        uint32_t w = 0, h = 0;
        downscale_luma(frame, kDetectWidth, luma_, w, h);
        if (w == 0 || h == 0) return false;
        const char* stage = "frame";
        try {
            // A video frame with a bitmap of its own, filled in place.
            VideoFrame video_frame(format_, static_cast<int32_t>(w), static_cast<int32_t>(h));
            SoftwareBitmap bitmap = video_frame.SoftwareBitmap();
            stage = "lock";
            {
                BitmapBuffer buffer = bitmap.LockBuffer(BitmapBufferAccessMode::Write);
                auto reference = buffer.CreateReference();
                uint8_t* data = nullptr;
                uint32_t capacity = 0;
                winrt::check_hresult(reference.as<IMemoryBufferByteAccess>()->GetBuffer(&data, &capacity));
                stage = "fill";
                const BitmapPlaneDescription y = buffer.GetPlaneDescription(0);
                if (y.Width < static_cast<int32_t>(w) || y.Height < static_cast<int32_t>(h) ||
                    static_cast<uint64_t>(y.StartIndex) + static_cast<uint64_t>(y.Stride) * h > capacity) {
                    throw winrt::hresult_error(E_BOUNDS);
                }
                for (uint32_t row = 0; row < h; ++row) {
                    std::memcpy(data + y.StartIndex + static_cast<size_t>(row) * y.Stride,
                                luma_.data() + static_cast<size_t>(row) * w, w);
                }
                if (format_ == BitmapPixelFormat::Nv12) {
                    // The chroma of the nearest camera sample.
                    const BitmapPlaneDescription uv = buffer.GetPlaneDescription(1);
                    if (static_cast<uint64_t>(uv.StartIndex) + static_cast<uint64_t>(uv.Stride) * (h / 2) > capacity) {
                        throw winrt::hresult_error(E_BOUNDS);
                    }
                    const uint8_t* src_uv = frame.nv12.data() + static_cast<size_t>(frame.width) * frame.height;
                    for (uint32_t row = 0; row < h / 2; ++row) {
                        uint8_t* dst = data + uv.StartIndex + static_cast<size_t>(row) * uv.Stride;
                        const uint32_t sy = std::min(row * frame.height / h, frame.height / 2 - 1);
                        const uint8_t* src = src_uv + static_cast<size_t>(sy) * frame.width;
                        for (uint32_t col = 0; col < w / 2; ++col) {
                            const uint32_t sx = std::min(col * frame.width / w, frame.width / 2 - 1) * 2;
                            dst[col * 2] = src[sx];
                            dst[col * 2 + 1] = src[sx + 1];
                        }
                    }
                }
                reference.Close();
                buffer.Close();
            }
            // The tracker needs the time of each frame: a frame with no time
            // fails with E_FAIL (measured on Windows 11, 2026-12-12).
            stage = "time";
            using TimeSpan = winrt::Windows::Foundation::TimeSpan;
            using TimeRef = winrt::Windows::Foundation::IReference<TimeSpan>;
            video_frame.RelativeTime(
                winrt::box_value(TimeSpan(std::chrono::microseconds(frame.capture_us))).as<TimeRef>());
            stage = "detect";
            const auto faces = tracker_.ProcessNextFrameAsync(video_frame).get();
            stage = "read";
            for (const auto& face : faces) {
                const auto box = face.FaceBox();
                FaceBox f{};
                f.x = static_cast<float>(box.X) / w;
                f.y = static_cast<float>(box.Y) / h;
                f.width = static_cast<float>(box.Width) / w;
                f.height = static_cast<float>(box.Height) / h;
                out.push_back(f);
            }
            video_frame.Close();
            return true;
        } catch (const winrt::hresult_error& e) {
            if (!failed_logged_) {
                failed_logged_ = true;
                MELLO_LOG_WARN(TAG, "the face detector failed at %s: hr=0x%08X", stage,
                               static_cast<uint32_t>(e.code()));
            }
            return false;
        }
    }

private:
    WinrtFaceTracker tracker_{nullptr};
    BitmapPixelFormat format_;
    std::vector<uint8_t> luma_;
    bool apartment_ = false;
    bool failed_logged_ = false;
};

}  // namespace

std::unique_ptr<FaceDetector> create_face_detector() {
    bool apartment = false;
    try {
        winrt::init_apartment(winrt::apartment_type::multi_threaded);
        apartment = true;
    } catch (const winrt::hresult_error&) {
        // The thread already has an apartment: use it.
    }
    try {
        if (!WinrtFaceTracker::IsSupported()) {
            MELLO_LOG_INFO(TAG, "this Windows has no face detector; head following is off");
            if (apartment) winrt::uninit_apartment();
            return nullptr;
        }
        // NV12 is the format every version takes; Gray8 where it does not.
        BitmapPixelFormat format = BitmapPixelFormat::Nv12;
        if (!WinrtFaceTracker::IsBitmapPixelFormatSupported(format)) {
            format = BitmapPixelFormat::Gray8;
            if (!WinrtFaceTracker::IsBitmapPixelFormatSupported(format)) {
                MELLO_LOG_WARN(TAG, "the face detector takes neither NV12 nor Gray8");
                if (apartment) winrt::uninit_apartment();
                return nullptr;
            }
        }
        WinrtFaceTracker tracker = WinrtFaceTracker::CreateAsync().get();
        auto detector = std::make_unique<WinFaceDetector>(std::move(tracker), format);
        if (apartment) detector->owns_apartment();
        MELLO_LOG_INFO(TAG, "face detector ready (%s)", format == BitmapPixelFormat::Nv12 ? "NV12" : "Gray8");
        return detector;
    } catch (const winrt::hresult_error& e) {
        MELLO_LOG_WARN(TAG, "the face detector did not start: hr=0x%08X", static_cast<uint32_t>(e.code()));
        if (apartment) winrt::uninit_apartment();
        return nullptr;
    }
}

}  // namespace mello::video
#endif
