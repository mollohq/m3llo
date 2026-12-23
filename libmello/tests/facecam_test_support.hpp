#pragma once
// Shared by the Facecam pipeline test and the Facecam probes (Windows and
// macOS): a capture source the caller controls, and a decode of what the
// host encoded.
//
// SyntheticCapture stands in for a game. It delivers BGRA pictures as WGC
// and ScreenCaptureKit do: at a frame rate while the picture moves, and
// nothing at all while it stands still. A real capture cannot be made to
// stand still on demand, and the still picture is the case the camera tick
// exists for.

#if defined(_WIN32) || defined(__APPLE__)

#ifdef _WIN32
#include <windows.h>

#include <d3d11.h>
#include <wrl/client.h>
#else
#include <CoreFoundation/CoreFoundation.h>
#include <CoreVideo/CoreVideo.h>
#endif

#include <atomic>
#include <chrono>
#include <condition_variable>
#include <cstdint>
#include <cstdio>
#include <cstring>
#include <mutex>
#include <string>
#include <thread>
#include <vector>

#include "video/capture_manager.hpp"
#include "video/capture_source.hpp"
#include "video/graphics_device.hpp"
#include "video/video_pipeline.hpp"

namespace facecam_test {

#ifdef _WIN32
using Microsoft::WRL::ComPtr;
#endif
using namespace mello::video;

inline uint64_t steady_us() {
    return static_cast<uint64_t>(std::chrono::duration_cast<std::chrono::microseconds>(
                                     std::chrono::steady_clock::now().time_since_epoch())
                                     .count());
}

/// What a test reads and sets on a SyntheticCapture after the manager owns it.
struct SyntheticControl {
    /// True: a frame at the frame rate, each one different. False: no frame.
    std::atomic<bool> moving{true};
    /// One more frame, also while the picture stands still.
    std::atomic<bool> poke{false};
    std::atomic<uint64_t> frames{0};
};

/// The colour of pixel (`x`, `y`) of game picture `i` of `count`: the flat
/// colour `bgra`, and a band across the middle with a light bar that moves
/// from picture to picture and a little texture, so the encoder has work.
/// Above and below the band the picture is flat: a test reads the colour
/// there.
inline uint32_t synthetic_pixel(uint32_t x, uint32_t y, uint32_t i, uint32_t count, uint32_t width,
                                uint32_t height, uint32_t bgra) {
    const uint32_t bar_x = (width - width / 8) * i / (count - 1);
    const bool band = y > height * 42 / 100 && y < height * 58 / 100;
    const bool bar = band && x >= bar_x && x < bar_x + width / 8;
    const uint32_t noise = band ? ((x * 7 + y * 13 + i * 31) & 0x1F) : 0;
    if (bar) return 0xFFE0E0E0;
    if (noise) return (bgra & 0xFF000000) | (((bgra & 0x00FEFEFE) >> 1) + noise * 0x00010101);
    return bgra;
}

#ifdef _WIN32
class SyntheticCapture final : public CaptureSource {
public:
    /// The game picture: `width` x `height`, the flat colour `bgra`, and a
    /// band across the middle with a light bar that moves from frame to
    /// frame.
    SyntheticCapture(uint32_t width, uint32_t height, uint32_t bgra,
                     std::shared_ptr<SyntheticControl> control)
        : width_(width), height_(height), colour_(bgra), control_(std::move(control)) {}
    ~SyntheticCapture() override { stop(); }

    bool initialize(const GraphicsDevice& device, const CaptureSourceDesc&) override {
        device_ = device.d3d11();
        if (!device_) return false;
        device_->GetImmediateContext(&context_);
        // A few pictures made once, shown in turn: the source then costs the
        // CPU nothing per frame, so a measurement sees only the pipeline.
        std::vector<uint8_t> pixels(static_cast<size_t>(width_) * height_ * 4);
        for (uint32_t i = 0; i < kPictures; ++i) {
            for (uint32_t y = 0; y < height_; ++y) {
                uint32_t* row = reinterpret_cast<uint32_t*>(pixels.data() + static_cast<size_t>(y) * width_ * 4);
                for (uint32_t x = 0; x < width_; ++x) {
                    row[x] = synthetic_pixel(x, y, i, kPictures, width_, height_, colour_);
                }
            }
            D3D11_TEXTURE2D_DESC desc{};
            desc.Width = width_;
            desc.Height = height_;
            desc.MipLevels = 1;
            desc.ArraySize = 1;
            desc.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
            desc.SampleDesc.Count = 1;
            desc.Usage = D3D11_USAGE_DEFAULT;
            desc.BindFlags = D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE;
            D3D11_SUBRESOURCE_DATA data{};
            data.pSysMem = pixels.data();
            data.SysMemPitch = width_ * 4;
            if (FAILED(device_->CreateTexture2D(&desc, &data, &pictures_[i]))) return false;
        }
        return true;
    }

    bool start(uint32_t target_fps, FrameCallback callback) override {
        if (running_.exchange(true)) return false;
        fps_ = target_fps == 0 ? 60 : target_fps;
        callback_ = std::move(callback);
        thread_ = std::thread([this] { run(); });
        return true;
    }

    void stop() override {
        if (!running_.exchange(false)) return;
        if (thread_.joinable()) thread_.join();
        callback_ = nullptr;
    }

    uint32_t width() const override { return width_; }
    uint32_t height() const override { return height_; }
    const char* backend_name() const override { return "synthetic"; }

private:
    static constexpr uint32_t kPictures = 8;

    void run() {
        const uint64_t start = steady_us();
        uint64_t n = 0;
        bool first = true;
        while (running_.load()) {
            const uint64_t due = start + n * 1'000'000ULL / fps_;
            const uint64_t now = steady_us();
            if (due > now) std::this_thread::sleep_for(std::chrono::microseconds(due - now));
            ++n;
            const bool poke = control_->poke.exchange(false);
            if (!first && !poke && !control_->moving.load()) continue;
            first = false;
            // A still picture that is poked shows the same picture again.
            if (control_->moving.load()) picture_ = (picture_ + 1) % kPictures;
            callback_(pictures_[picture_].Get(), steady_us());
            control_->frames.fetch_add(1);
        }
    }

    uint32_t width_;
    uint32_t height_;
    uint32_t colour_;
    std::shared_ptr<SyntheticControl> control_;
    ComPtr<ID3D11Device> device_;
    ComPtr<ID3D11DeviceContext> context_;
    ComPtr<ID3D11Texture2D> pictures_[kPictures];
    uint32_t picture_ = 0;
    uint32_t fps_ = 60;
    FrameCallback callback_;
    std::thread thread_;
    std::atomic<bool> running_{false};
};

/// A capture manager over a SyntheticCapture, on a device of its own, for
/// `VideoPipeline::set_capture_manager_for_test`. Null when there is no GPU.
inline std::shared_ptr<CaptureManager> make_synthetic_manager(uint32_t width, uint32_t height,
                                                              uint32_t bgra,
                                                              std::shared_ptr<SyntheticControl> control) {
    GraphicsDevice device = create_d3d11_device();
    if (!device.handle) return nullptr;
    CaptureSourceDesc desc{};
    desc.mode = CaptureMode::Monitor;
    desc.monitor_index = 0;
    return CaptureManager::create_from(
        device, std::make_unique<SyntheticCapture>(width, height, bgra, std::move(control)), desc);
}

#else  // macOS

/// The same game, as ScreenCaptureKit gives it: BGRA CVPixelBuffers on
/// IOSurfaces.
class SyntheticCapture final : public CaptureSource {
public:
    SyntheticCapture(uint32_t width, uint32_t height, uint32_t bgra,
                     std::shared_ptr<SyntheticControl> control)
        : width_(width), height_(height), colour_(bgra), control_(std::move(control)) {}
    ~SyntheticCapture() override {
        stop();
        for (CVPixelBufferRef& picture : pictures_) {
            if (picture) CVPixelBufferRelease(picture);
            picture = nullptr;
        }
    }

    bool initialize(const GraphicsDevice&, const CaptureSourceDesc&) override {
        // A few pictures made once, shown in turn: the source then costs the
        // CPU nothing per frame, so a measurement sees only the pipeline.
        const void* keys[] = {kCVPixelBufferIOSurfacePropertiesKey};
        CFDictionaryRef empty = CFDictionaryCreate(kCFAllocatorDefault, nullptr, nullptr, 0,
                                                   &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
        const void* values[] = {empty};
        CFDictionaryRef attributes = CFDictionaryCreate(kCFAllocatorDefault, keys, values, 1,
                                                        &kCFTypeDictionaryKeyCallBacks,
                                                        &kCFTypeDictionaryValueCallBacks);
        bool ok = true;
        for (uint32_t i = 0; i < kPictures && ok; ++i) {
            ok = CVPixelBufferCreate(kCFAllocatorDefault, width_, height_, kCVPixelFormatType_32BGRA, attributes,
                                     &pictures_[i]) == kCVReturnSuccess;
            if (!ok) break;
            // sRGB, as a screen capture says of its pictures.
            CVBufferSetAttachment(pictures_[i], kCVImageBufferColorPrimariesKey,
                                  kCVImageBufferColorPrimaries_ITU_R_709_2, kCVAttachmentMode_ShouldPropagate);
            CVBufferSetAttachment(pictures_[i], kCVImageBufferTransferFunctionKey,
                                  kCVImageBufferTransferFunction_sRGB, kCVAttachmentMode_ShouldPropagate);
            CVPixelBufferLockBaseAddress(pictures_[i], 0);
            uint8_t* base = static_cast<uint8_t*>(CVPixelBufferGetBaseAddress(pictures_[i]));
            const size_t stride = CVPixelBufferGetBytesPerRow(pictures_[i]);
            for (uint32_t y = 0; y < height_; ++y) {
                uint32_t* row = reinterpret_cast<uint32_t*>(base + static_cast<size_t>(y) * stride);
                for (uint32_t x = 0; x < width_; ++x) {
                    row[x] = synthetic_pixel(x, y, i, kPictures, width_, height_, colour_);
                }
            }
            CVPixelBufferUnlockBaseAddress(pictures_[i], 0);
        }
        CFRelease(attributes);
        CFRelease(empty);
        return ok;
    }

    bool start(uint32_t target_fps, FrameCallback callback) override {
        if (running_.exchange(true)) return false;
        fps_ = target_fps == 0 ? 60 : target_fps;
        callback_ = std::move(callback);
        thread_ = std::thread([this] { run(); });
        return true;
    }

    void stop() override {
        if (!running_.exchange(false)) return;
        if (thread_.joinable()) thread_.join();
        callback_ = nullptr;
    }

    uint32_t width() const override { return width_; }
    uint32_t height() const override { return height_; }
    const char* backend_name() const override { return "synthetic"; }

private:
    static constexpr uint32_t kPictures = 8;

    void run() {
        const uint64_t start = steady_us();
        uint64_t n = 0;
        bool first = true;
        while (running_.load()) {
            const uint64_t due = start + n * 1'000'000ULL / fps_;
            const uint64_t now = steady_us();
            if (due > now) std::this_thread::sleep_for(std::chrono::microseconds(due - now));
            ++n;
            const bool poke = control_->poke.exchange(false);
            if (!first && !poke && !control_->moving.load()) continue;
            first = false;
            // A still picture that is poked shows the same picture again.
            if (control_->moving.load()) picture_ = (picture_ + 1) % kPictures;
            callback_(pictures_[picture_], steady_us());
            control_->frames.fetch_add(1);
        }
    }

    uint32_t width_;
    uint32_t height_;
    uint32_t colour_;
    std::shared_ptr<SyntheticControl> control_;
    CVPixelBufferRef pictures_[kPictures] = {};
    uint32_t picture_ = 0;
    uint32_t fps_ = 60;
    FrameCallback callback_;
    std::thread thread_;
    std::atomic<bool> running_{false};
};

/// A capture manager over a SyntheticCapture, for
/// `VideoPipeline::set_capture_manager_for_test`.
inline std::shared_ptr<CaptureManager> make_synthetic_manager(uint32_t width, uint32_t height,
                                                              uint32_t bgra,
                                                              std::shared_ptr<SyntheticControl> control) {
    CaptureSourceDesc desc{};
    desc.mode = CaptureMode::Monitor;
    desc.monitor_index = 0;
    return CaptureManager::create_from(
        GraphicsDevice{}, std::make_unique<SyntheticCapture>(width, height, bgra, std::move(control)), desc);
}

#endif  // _WIN32 / macOS

struct Packet {
    std::vector<uint8_t> data;
    bool keyframe = false;
    uint64_t timestamp_us = 0;
};

/// The encoded packets of a host, as its packet callback gives them.
class PacketLog {
public:
    VideoPipeline::PacketCallback callback() {
        return [this](const uint8_t* data, size_t size, bool keyframe, uint64_t ts) {
            std::lock_guard<std::mutex> lock(mutex_);
            // Only the group of pictures in progress: a decode starts at a
            // keyframe, and a long run must not keep every packet.
            if (keyframe) packets_.clear();
            packets_.push_back({std::vector<uint8_t>(data, data + size), keyframe, ts});
            ++count_;
            bytes_ += size;
        };
    }
    uint64_t count() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return count_;
    }
    uint64_t bytes() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return bytes_;
    }
    /// The packets from the last keyframe on.
    std::vector<Packet> group() const {
        std::lock_guard<std::mutex> lock(mutex_);
        return packets_;
    }

private:
    mutable std::mutex mutex_;
    std::vector<Packet> packets_;
    uint64_t count_ = 0;
    uint64_t bytes_ = 0;
};

struct Rgba {
    uint32_t width = 0;
    uint32_t height = 0;
    std::vector<uint8_t> pixels;
    const uint8_t* at(uint32_t x, uint32_t y) const {
        return pixels.data() + (static_cast<size_t>(y) * width + x) * 4;
    }
};

/// Decodes `group` (a keyframe and what follows it) with the viewer of
/// `pipeline` and gives the last picture it shows. Empty when no picture
/// came.
inline Rgba decode_last_picture(VideoPipeline& pipeline, const std::vector<Packet>& group,
                                uint32_t width, uint32_t height) {
    Rgba out;
    if (group.empty() || !group.front().keyframe) return out;
    std::mutex mutex;
    PipelineConfig config{};
    config.width = width;
    config.height = height;
    config.fps = 30;
    config.bitrate_kbps = 5000;
    auto on_frame = [&](const uint8_t* rgba, uint32_t w, uint32_t h, uint64_t) {
        std::lock_guard<std::mutex> lock(mutex);
        out.width = w;
        out.height = h;
        out.pixels.assign(rgba, rgba + static_cast<size_t>(w) * h * 4);
    };
#ifdef _WIN32
    // The Media Foundation decoder: a part of Windows, so the picture is
    // the same on every machine. The NVDEC interop does not run in every
    // session (it fails in a remote one), and this is not a decoder test.
    SetEnvironmentVariableA("MELLO_WINDOWS_DECODER", "mf");
    const bool started = pipeline.start_viewer(config, on_frame);
    SetEnvironmentVariableA("MELLO_WINDOWS_DECODER", nullptr);
#else
    const bool started = pipeline.start_viewer(config, on_frame);
#endif
    if (!started) return out;
    for (const Packet& p : group) {
        pipeline.feed_packet(p.data.data(), p.data.size(), p.keyframe);
        // The viewer shows a frame only from present_frame.
        for (int i = 0; i < 4; ++i) {
            pipeline.present_frame();
            std::this_thread::sleep_for(std::chrono::milliseconds(2));
        }
    }
    for (int i = 0; i < 100; ++i) {
        pipeline.present_frame();
        std::this_thread::sleep_for(std::chrono::milliseconds(5));
    }
    pipeline.stop_viewer();
    std::lock_guard<std::mutex> lock(mutex);
    return out;
}

/// A 32 bit BMP of `picture`, for a look by eye.
inline bool save_bmp(const std::string& path, const Rgba& picture) {
    if (picture.pixels.empty()) return false;
    FILE* f = std::fopen(path.c_str(), "wb");
    if (!f) return false;
    const uint32_t row_bytes = picture.width * 4;
    const uint32_t image_size = row_bytes * picture.height;
    const uint32_t file_size = 54 + image_size;
    uint8_t header[54]{};
    header[0] = 'B';
    header[1] = 'M';
    std::memcpy(header + 2, &file_size, 4);
    const uint32_t offset = 54;
    std::memcpy(header + 10, &offset, 4);
    const uint32_t dib = 40;
    std::memcpy(header + 14, &dib, 4);
    std::memcpy(header + 18, &picture.width, 4);
    const int32_t top_down = -static_cast<int32_t>(picture.height);
    std::memcpy(header + 22, &top_down, 4);
    const uint16_t planes = 1;
    std::memcpy(header + 26, &planes, 2);
    const uint16_t bpp = 32;
    std::memcpy(header + 28, &bpp, 2);
    std::memcpy(header + 34, &image_size, 4);
    std::fwrite(header, 1, 54, f);
    std::vector<uint8_t> row(row_bytes);
    for (uint32_t y = 0; y < picture.height; ++y) {
        const uint8_t* src = picture.at(0, y);
        for (uint32_t x = 0; x < picture.width; ++x) {
            row[x * 4 + 0] = src[x * 4 + 2];
            row[x * 4 + 1] = src[x * 4 + 1];
            row[x * 4 + 2] = src[x * 4 + 0];
            row[x * 4 + 3] = 255;
        }
        std::fwrite(row.data(), 1, row_bytes, f);
    }
    std::fclose(f);
    return true;
}

}  // namespace facecam_test

#endif
