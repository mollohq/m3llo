#ifdef _WIN32
// The camera on Windows: Media Foundation, a source reader in asynchronous
// mode.
//
// Format. The reader is asked for an NV12 format, then YUY2, at 540 lines
// or less and about 30 frames per second, and gives NV12. Windows lists the
// MJPEG formats of a camera as NV12 too and decodes them in its camera
// service, not in this process: such a format counts as NV12 here. MJPEG
// itself costs a decode on the CPU in this process, so it is the last
// choice.
//
// Threads.
//  - A control thread of the source does every Media Foundation call that
//    opens or closes the device, in a multithreaded apartment of its own.
//    `start` and `stop` wait for it with a bound, so a camera driver that
//    hangs never holds the caller: the thread is then left to end by itself
//    and what it holds stays allocated.
//  - `OnReadSample` runs on a Media Foundation work queue thread. It copies
//    the picture into a pooled frame, calls the frame callback and asks for
//    the next sample.
// All of them share one state block by `shared_ptr`. The frame callback is
// called under `callback_mutex`; `stop` clears it under the same mutex, so
// no call starts after `stop` returns.

#include "camera_source.hpp"

#include "../util/log.hpp"

#include <windows.h>

#include <mfapi.h>
#include <mferror.h>
#include <mfidl.h>
#include <mfreadwrite.h>
#include <wrl/client.h>

#include <algorithm>
#include <chrono>
#include <cmath>
#include <condition_variable>
#include <cstring>
#include <thread>

using Microsoft::WRL::ComPtr;

namespace mello::video {

namespace {

constexpr const char* TAG = "video/camera";

constexpr DWORD kVideoStream = static_cast<DWORD>(MF_SOURCE_READER_FIRST_VIDEO_STREAM);
constexpr auto kOpenDeadline = std::chrono::seconds(8);
constexpr auto kCloseDeadline = std::chrono::seconds(3);
constexpr uint32_t kWantHeight = kCameraHeight;
constexpr uint32_t kWantFps = kCameraFps;

uint64_t steady_us() {
    return static_cast<uint64_t>(std::chrono::duration_cast<std::chrono::microseconds>(
                                     std::chrono::steady_clock::now().time_since_epoch())
                                     .count());
}

std::string utf8(const wchar_t* wide) {
    if (!wide) return {};
    const int n = WideCharToMultiByte(CP_UTF8, 0, wide, -1, nullptr, 0, nullptr, nullptr);
    if (n <= 1) return {};
    std::string out(static_cast<size_t>(n - 1), '\0');
    WideCharToMultiByte(CP_UTF8, 0, wide, -1, out.data(), n, nullptr, nullptr);
    return out;
}

std::wstring wide(const std::string& s) {
    if (s.empty()) return {};
    const int n = MultiByteToWideChar(CP_UTF8, 0, s.c_str(), -1, nullptr, 0);
    if (n <= 1) return {};
    std::wstring out(static_cast<size_t>(n - 1), L'\0');
    MultiByteToWideChar(CP_UTF8, 0, s.c_str(), -1, out.data(), n);
    return out;
}

// COM and Media Foundation for the calling thread, for the life of the object.
struct MfScope {
    bool com = false;
    bool mf = false;
    MfScope() {
        const HRESULT hr = CoInitializeEx(nullptr, COINIT_MULTITHREADED);
        com = SUCCEEDED(hr);  // S_FALSE and RPC_E_CHANGED_MODE: usable, not ours to undo
        if (hr == RPC_E_CHANGED_MODE) com = false;
        mf = SUCCEEDED(MFStartup(MF_VERSION, MFSTARTUP_NOSOCKET));
    }
    ~MfScope() {
        if (mf) MFShutdown();
        if (com) CoUninitialize();
    }
};

// The video capture devices, as activation objects.
struct DeviceList {
    IMFActivate** items = nullptr;
    UINT32 count = 0;
    ~DeviceList() {
        for (UINT32 i = 0; i < count; ++i) {
            if (items[i]) items[i]->Release();
        }
        if (items) CoTaskMemFree(items);
    }
};

bool list_devices(DeviceList& out) {
    ComPtr<IMFAttributes> attributes;
    if (FAILED(MFCreateAttributes(&attributes, 1))) return false;
    if (FAILED(attributes->SetGUID(MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE,
                                   MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE_VIDCAP_GUID))) {
        return false;
    }
    return SUCCEEDED(MFEnumDeviceSources(attributes.Get(), &out.items, &out.count));
}

std::string device_string(IMFActivate* device, const GUID& key) {
    wchar_t* value = nullptr;
    UINT32 length = 0;
    if (FAILED(device->GetAllocatedString(key, &value, &length)) || !value) return {};
    std::string out = utf8(value);
    CoTaskMemFree(value);
    return out;
}

enum class Pixel { Nv12, Yuy2 };

struct Format {
    uint32_t width = 0;
    uint32_t height = 0;
    LONG stride = 0;
    Pixel pixel = Pixel::Nv12;
    CameraMatrix matrix = CameraMatrix::Bt709;
    bool full_range = false;
};

// Lower is better: an uncompressed format first, then the height nearest to
// 540 from below, then the rate nearest to 30.
struct NativeChoice {
    DWORD index = 0;
    GUID subtype{};
    uint32_t width = 0;
    uint32_t height = 0;
    double fps = 0.0;
    long long score = 0;
    bool valid = false;
};

long long score_native(const GUID& subtype, uint32_t height, double fps) {
    long long score = 0;
    if (subtype == MFVideoFormat_NV12) {
        score += 0;
    } else if (subtype == MFVideoFormat_YUY2) {
        score += 1'000;
    } else if (subtype == MFVideoFormat_MJPG) {
        score += 100'000;
    } else {
        score += 200'000;  // another format: the reader may convert it
    }
    // More lines cost memory for nothing; far fewer are soft.
    if (height > kWantHeight) {
        score += 20'000 + (height - kWantHeight);
    } else {
        score += (kWantHeight - height) * 10;
    }
    if (fps < 24.0) {
        score += 50'000;
    } else {
        score += static_cast<long long>(std::abs(fps - kWantFps) * 10.0);
    }
    return score;
}

NativeChoice choose_native(IMFSourceReader* reader) {
    NativeChoice best{};
    for (DWORD i = 0;; ++i) {
        ComPtr<IMFMediaType> type;
        const HRESULT hr = reader->GetNativeMediaType(kVideoStream, i, &type);
        if (FAILED(hr)) break;
        GUID subtype{};
        UINT32 w = 0, h = 0, num = 0, den = 0;
        if (FAILED(type->GetGUID(MF_MT_SUBTYPE, &subtype))) continue;
        if (FAILED(MFGetAttributeSize(type.Get(), MF_MT_FRAME_SIZE, &w, &h)) || w < 2 || h < 2) continue;
        double fps = kWantFps;
        if (SUCCEEDED(MFGetAttributeRatio(type.Get(), MF_MT_FRAME_RATE, &num, &den)) && den != 0) {
            fps = static_cast<double>(num) / den;
        }
        const long long score = score_native(subtype, h, fps);
        if (!best.valid || score < best.score) {
            best = {i, subtype, w, h, fps, score, true};
        }
    }
    return best;
}

// Rows of YUY2 (Y0 U Y1 V) to NV12. The chroma of two rows is averaged.
void yuy2_to_nv12(const uint8_t* src, LONG stride, uint32_t width, uint32_t height, uint8_t* dst) {
    uint8_t* dst_y = dst;
    uint8_t* dst_uv = dst + static_cast<size_t>(width) * height;
    for (uint32_t y = 0; y < height; ++y) {
        const uint8_t* row = src + static_cast<ptrdiff_t>(y) * stride;
        uint8_t* out = dst_y + static_cast<size_t>(y) * width;
        for (uint32_t x = 0; x < width; ++x) out[x] = row[x * 2];
    }
    for (uint32_t y = 0; y + 1 < height; y += 2) {
        const uint8_t* row0 = src + static_cast<ptrdiff_t>(y) * stride;
        const uint8_t* row1 = row0 + stride;
        uint8_t* out = dst_uv + static_cast<size_t>(y / 2) * width;
        for (uint32_t x = 0; x + 1 < width; x += 2) {
            out[x] = static_cast<uint8_t>((row0[x * 2 + 1] + row1[x * 2 + 1] + 1) / 2);
            out[x + 1] = static_cast<uint8_t>((row0[x * 2 + 3] + row1[x * 2 + 3] + 1) / 2);
        }
    }
}

// One NV12 picture scaled down by a whole `factor`, each output sample the
// mean of a factor x factor block. For a camera that has only large formats.
void downscale_nv12(const uint8_t* y, const uint8_t* uv, LONG stride, uint32_t factor, uint32_t out_w,
                    uint32_t out_h, uint8_t* dst) {
    const uint32_t area = factor * factor;
    for (uint32_t oy = 0; oy < out_h; ++oy) {
        uint8_t* out = dst + static_cast<size_t>(oy) * out_w;
        for (uint32_t ox = 0; ox < out_w; ++ox) {
            uint32_t sum = 0;
            for (uint32_t dy = 0; dy < factor; ++dy) {
                const uint8_t* row = y + static_cast<ptrdiff_t>(oy * factor + dy) * stride + ox * factor;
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
                const uint8_t* row = uv + static_cast<ptrdiff_t>(oy * factor + dy) * stride + ox * factor * 2;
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

struct MfState {
    std::string device_id;

    // start, stop and the control thread.
    std::mutex mutex;
    std::condition_variable cv;
    bool open_done = false;
    bool open_ok = false;
    bool stop_requested = false;
    bool flushed = false;
    bool closed = false;

    // The frame callback. Null after stop.
    std::mutex callback_mutex;
    CameraSource::FrameCallback on_frame;

    std::atomic<bool> failed{false};

    // Read path (the work queue thread, after the open).
    Format format{};
    CameraFramePool pool;
    uint64_t serial = 0;
    uint64_t last_frame_us = 0;
    uint64_t frames_logged = 0;
};

class ReaderCallback final : public IMFSourceReaderCallback {
public:
    explicit ReaderCallback(std::shared_ptr<MfState> state) : state_(std::move(state)) {}

    // The reader, for the next ReadSample. Set by the control thread before
    // the first read, cleared by it when the device closes.
    void set_reader(IMFSourceReader* reader) {
        std::lock_guard<std::mutex> lock(reader_mutex_);
        reader_ = reader;
    }

    STDMETHODIMP QueryInterface(REFIID iid, void** out) override {
        if (!out) return E_POINTER;
        if (iid == __uuidof(IUnknown) || iid == __uuidof(IMFSourceReaderCallback)) {
            *out = static_cast<IMFSourceReaderCallback*>(this);
            AddRef();
            return S_OK;
        }
        *out = nullptr;
        return E_NOINTERFACE;
    }
    STDMETHODIMP_(ULONG) AddRef() override { return ++refs_; }
    STDMETHODIMP_(ULONG) Release() override {
        const ULONG left = --refs_;
        if (left == 0) delete this;
        return left;
    }

    STDMETHODIMP OnReadSample(HRESULT status, DWORD, DWORD flags, LONGLONG, IMFSample* sample) override {
        if (FAILED(status) || (flags & (MF_SOURCE_READERF_ERROR | MF_SOURCE_READERF_ENDOFSTREAM))) {
            if (!state_->failed.exchange(true)) {
                MELLO_LOG_WARN(TAG, "the camera stopped: hr=0x%08lX flags=0x%lX", status, flags);
            }
            return S_OK;
        }
        if (flags & (MF_SOURCE_READERF_NATIVEMEDIATYPECHANGED | MF_SOURCE_READERF_CURRENTMEDIATYPECHANGED)) {
            // A camera that changes its format while it runs: its frames no
            // longer fit the size read at the open.
            if (!state_->failed.exchange(true)) {
                MELLO_LOG_WARN(TAG, "the camera changed its format; it is closed");
            }
            return S_OK;
        }
        if (sample) deliver(sample);

        std::lock_guard<std::mutex> lock(reader_mutex_);
        if (reader_) {
            const HRESULT hr = reader_->ReadSample(kVideoStream, 0, nullptr, nullptr, nullptr, nullptr);
            if (FAILED(hr) && !state_->failed.exchange(true)) {
                MELLO_LOG_WARN(TAG, "the camera gives no more frames: hr=0x%08lX", hr);
            }
        }
        return S_OK;
    }
    STDMETHODIMP OnEvent(DWORD, IMFMediaEvent*) override { return S_OK; }
    STDMETHODIMP OnFlush(DWORD) override {
        {
            std::lock_guard<std::mutex> lock(state_->mutex);
            state_->flushed = true;
        }
        state_->cv.notify_all();
        return S_OK;
    }

private:
    ~ReaderCallback() = default;

    void deliver(IMFSample* sample) {
        const uint64_t now = steady_us();
        // A camera that gives 60 frames per second: every other one is enough.
        const uint64_t min_gap = 1'000'000ULL / kWantFps * 85 / 100;
        if (state_->last_frame_us != 0 && now - state_->last_frame_us < min_gap) return;

        ComPtr<IMFMediaBuffer> buffer;
        if (FAILED(sample->ConvertToContiguousBuffer(&buffer))) return;

        const Format& f = state_->format;
        const uint32_t w = f.width & ~1u;
        const uint32_t h = f.height & ~1u;
        // Rows in the buffer: all of the picture, also an odd last line.
        const size_t rows = f.pixel == Pixel::Nv12 ? static_cast<size_t>(f.height) * 3 / 2 : f.height;

        BYTE* data = nullptr;
        LONG stride = f.stride;
        DWORD length = 0;
        ComPtr<IMF2DBuffer> buffer2d;
        const bool is_2d = SUCCEEDED(buffer.As(&buffer2d));
        if (is_2d) {
            if (FAILED(buffer2d->Lock2D(&data, &stride))) return;
            if (FAILED(buffer->GetCurrentLength(&length))) length = 0;
        } else {
            DWORD max_length = 0;
            if (FAILED(buffer->Lock(&data, &max_length, &length))) return;
        }

        const size_t row_bytes = f.pixel == Pixel::Nv12 ? f.width : static_cast<size_t>(f.width) * 2;
        const bool fits = data && stride > 0 && static_cast<size_t>(stride) >= row_bytes &&
                          (length == 0 || static_cast<size_t>(stride) * rows <= length);
        // A camera with only large formats (1080 lines and more): halve it,
        // or more, down to about `kCameraHeight` lines.
        const uint32_t factor = f.pixel == Pixel::Nv12 ? std::max<uint32_t>(1, f.height / kCameraHeight) : 1;
        if (fits && factor > 1) {
            const uint32_t out_w = (f.width / factor) & ~1u;
            const uint32_t out_h = (f.height / factor) & ~1u;
            auto frame = state_->pool.take(out_w, out_h);
            downscale_nv12(data, data + static_cast<size_t>(stride) * f.height, stride, factor, out_w, out_h,
                           frame->nv12.data());
            frame->capture_us = now;
            frame->serial = ++state_->serial;
            frame->matrix = f.matrix;
            frame->full_range = f.full_range;
            state_->last_frame_us = now;
            std::lock_guard<std::mutex> lock(state_->callback_mutex);
            if (state_->on_frame) state_->on_frame(std::move(frame));
        } else if (fits) {
            auto frame = state_->pool.take(w, h);
            if (f.pixel == Pixel::Nv12) {
                uint8_t* dst = frame->nv12.data();
                for (uint32_t y = 0; y < h; ++y) {
                    std::memcpy(dst + static_cast<size_t>(y) * w, data + static_cast<size_t>(y) * stride, w);
                }
                const BYTE* uv = data + static_cast<size_t>(stride) * f.height;
                uint8_t* dst_uv = dst + static_cast<size_t>(w) * h;
                for (uint32_t y = 0; y < h / 2; ++y) {
                    std::memcpy(dst_uv + static_cast<size_t>(y) * w, uv + static_cast<size_t>(y) * stride, w);
                }
            } else {
                yuy2_to_nv12(data, stride, w, h, frame->nv12.data());
            }
            frame->capture_us = now;
            frame->serial = ++state_->serial;
            frame->matrix = f.matrix;
            frame->full_range = f.full_range;
            state_->last_frame_us = now;

            std::lock_guard<std::mutex> lock(state_->callback_mutex);
            if (state_->on_frame) state_->on_frame(std::move(frame));
        } else if (state_->frames_logged++ == 0) {
            MELLO_LOG_WARN(TAG, "a camera buffer does not fit its format (stride %ld, %lu bytes)", stride,
                           length);
        }

        if (is_2d) {
            buffer2d->Unlock2D();
        } else {
            buffer->Unlock();
        }
    }

    std::atomic<ULONG> refs_{1};
    std::shared_ptr<MfState> state_;
    std::mutex reader_mutex_;
    IMFSourceReader* reader_ = nullptr;  // not owned; under reader_mutex_
};

// The output format of the reader after `SetCurrentMediaType`.
bool read_format(IMFSourceReader* reader, Format& out) {
    ComPtr<IMFMediaType> type;
    if (FAILED(reader->GetCurrentMediaType(kVideoStream, &type))) return false;
    GUID subtype{};
    UINT32 w = 0, h = 0;
    if (FAILED(type->GetGUID(MF_MT_SUBTYPE, &subtype))) return false;
    if (FAILED(MFGetAttributeSize(type.Get(), MF_MT_FRAME_SIZE, &w, &h)) || w < 2 || h < 2) return false;
    if (subtype == MFVideoFormat_NV12) {
        out.pixel = Pixel::Nv12;
    } else if (subtype == MFVideoFormat_YUY2) {
        out.pixel = Pixel::Yuy2;
    } else {
        return false;
    }
    out.width = w;
    out.height = h;
    LONG stride = static_cast<LONG>(MFGetAttributeUINT32(type.Get(), MF_MT_DEFAULT_STRIDE, 0));
    if (stride <= 0) {
        if (FAILED(MFGetStrideForBitmapInfoHeader(subtype.Data1, w, &stride)) || stride <= 0) {
            stride = out.pixel == Pixel::Nv12 ? static_cast<LONG>(w) : static_cast<LONG>(w) * 2;
        }
    }
    out.stride = stride;
    // Windows' rule for a type that does not say: BT.601 up to 576 lines,
    // BT.709 over it, studio range.
    const UINT32 matrix = MFGetAttributeUINT32(type.Get(), MF_MT_YUV_MATRIX, MFVideoTransferMatrix_Unknown);
    if (matrix == MFVideoTransferMatrix_BT709) {
        out.matrix = CameraMatrix::Bt709;
    } else if (matrix == MFVideoTransferMatrix_BT601) {
        out.matrix = CameraMatrix::Bt601;
    } else {
        out.matrix = h <= 576 ? CameraMatrix::Bt601 : CameraMatrix::Bt709;
    }
    out.full_range =
        MFGetAttributeUINT32(type.Get(), MF_MT_VIDEO_NOMINAL_RANGE, MFNominalRange_Unknown) == MFNominalRange_0_255;
    return true;
}

bool set_output(IMFSourceReader* reader, const NativeChoice& native, const GUID& subtype) {
    ComPtr<IMFMediaType> type;
    if (FAILED(MFCreateMediaType(&type))) return false;
    if (FAILED(type->SetGUID(MF_MT_MAJOR_TYPE, MFMediaType_Video)) ||
        FAILED(type->SetGUID(MF_MT_SUBTYPE, subtype)) ||
        FAILED(MFSetAttributeSize(type.Get(), MF_MT_FRAME_SIZE, native.width, native.height))) {
        return false;
    }
    return SUCCEEDED(reader->SetCurrentMediaType(kVideoStream, nullptr, type.Get()));
}

// The control thread: open, wait for the stop, close.
void control_thread(std::shared_ptr<MfState> state) {
    MfScope scope;
    ComPtr<IMFMediaSource> source;
    ComPtr<IMFSourceReader> reader;
    ReaderCallback* callback = nullptr;  // one reference held here

    auto open = [&]() -> bool {
        if (!scope.mf) {
            MELLO_LOG_ERROR(TAG, "Media Foundation did not start");
            return false;
        }
        ComPtr<IMFAttributes> device_attributes;
        if (FAILED(MFCreateAttributes(&device_attributes, 2))) return false;
        device_attributes->SetGUID(MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE,
                                   MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE_VIDCAP_GUID);
        std::string id = state->device_id;
        if (id.empty()) {
            DeviceList devices;
            if (!list_devices(devices) || devices.count == 0) {
                MELLO_LOG_WARN(TAG, "no camera found");
                return false;
            }
            id = device_string(devices.items[0], MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE_VIDCAP_SYMBOLIC_LINK);
        }
        device_attributes->SetString(MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE_VIDCAP_SYMBOLIC_LINK, wide(id).c_str());
        HRESULT hr = MFCreateDeviceSource(device_attributes.Get(), &source);
        if (FAILED(hr)) {
            // E_ACCESSDENIED: the Windows privacy setting for the camera is
            // off. 0xC00D3704 and 0xC00D3EA3: another app has the camera.
            MELLO_LOG_WARN(TAG, "the camera did not open: hr=0x%08lX", hr);
            return false;
        }

        callback = new ReaderCallback(state);
        ComPtr<IMFAttributes> reader_attributes;
        if (FAILED(MFCreateAttributes(&reader_attributes, 3))) return false;
        reader_attributes->SetUnknown(MF_SOURCE_READER_ASYNC_CALLBACK, callback);
        // Lets the reader convert YUY2 or a decoded MJPEG picture to NV12.
        reader_attributes->SetUINT32(MF_SOURCE_READER_ENABLE_ADVANCED_VIDEO_PROCESSING, TRUE);
        hr = MFCreateSourceReaderFromMediaSource(source.Get(), reader_attributes.Get(), &reader);
        if (FAILED(hr)) {
            MELLO_LOG_WARN(TAG, "the camera reader was not made: hr=0x%08lX", hr);
            return false;
        }

        const NativeChoice native = choose_native(reader.Get());
        if (!native.valid) {
            MELLO_LOG_WARN(TAG, "the camera has no video format");
            return false;
        }
        ComPtr<IMFMediaType> native_type;
        if (FAILED(reader->GetNativeMediaType(kVideoStream, native.index, &native_type)) ||
            FAILED(reader->SetCurrentMediaType(kVideoStream, nullptr, native_type.Get()))) {
            MELLO_LOG_WARN(TAG, "the camera refused its own format");
            return false;
        }
        // NV12 from the reader. A reader that cannot convert gives YUY2, and
        // this file converts it.
        if (!set_output(reader.Get(), native, MFVideoFormat_NV12) &&
            !set_output(reader.Get(), native, MFVideoFormat_YUY2)) {
            MELLO_LOG_WARN(TAG, "the camera gives neither NV12 nor YUY2");
            return false;
        }
        reader->SetStreamSelection(static_cast<DWORD>(MF_SOURCE_READER_ALL_STREAMS), FALSE);
        reader->SetStreamSelection(kVideoStream, TRUE);
        if (!read_format(reader.Get(), state->format)) {
            MELLO_LOG_WARN(TAG, "the camera's output format could not be read");
            return false;
        }
        const bool mjpeg = native.subtype == MFVideoFormat_MJPG;
        MELLO_LOG_INFO(TAG, "camera format: %ux%u at %.0f fps, %s%s, %s %s range", state->format.width,
                       state->format.height, native.fps, state->format.pixel == Pixel::Nv12 ? "NV12" : "YUY2",
                       mjpeg ? " (decoded from MJPEG on the CPU)" : "",
                       state->format.matrix == CameraMatrix::Bt709 ? "BT.709" : "BT.601",
                       state->format.full_range ? "full" : "studio");

        callback->set_reader(reader.Get());
        hr = reader->ReadSample(kVideoStream, 0, nullptr, nullptr, nullptr, nullptr);
        if (FAILED(hr)) {
            MELLO_LOG_WARN(TAG, "the first camera read failed: hr=0x%08lX", hr);
            return false;
        }
        return true;
    };

    const bool ok = open();
    {
        std::lock_guard<std::mutex> lock(state->mutex);
        state->open_ok = ok;
        state->open_done = true;
    }
    state->cv.notify_all();

    if (ok) {
        std::unique_lock<std::mutex> lock(state->mutex);
        state->cv.wait(lock, [&] { return state->stop_requested; });
    }

    // Close. No new read starts, the reader drops what is in flight, and the
    // release of the reader shuts the source down, which turns the camera
    // light off.
    if (callback) callback->set_reader(nullptr);
    if (reader && ok) {
        if (SUCCEEDED(reader->Flush(static_cast<DWORD>(MF_SOURCE_READER_ALL_STREAMS)))) {
            std::unique_lock<std::mutex> lock(state->mutex);
            state->cv.wait_for(lock, kCloseDeadline, [&] { return state->flushed; });
        }
    }
    reader.Reset();
    if (source) source->Shutdown();
    source.Reset();
    if (callback) callback->Release();
    {
        std::lock_guard<std::mutex> lock(state->mutex);
        state->closed = true;
    }
    state->cv.notify_all();
}

class MfCamera final : public CameraSource {
public:
    explicit MfCamera(std::string device_id) : device_id_(std::move(device_id)) {}
    ~MfCamera() override { stop(); }

    bool start(FrameCallback on_frame) override {
        if (!on_frame || state_) return false;
        state_ = std::make_shared<MfState>();
        state_->device_id = device_id_;
        state_->on_frame = std::move(on_frame);
        thread_ = std::thread(control_thread, state_);

        std::unique_lock<std::mutex> lock(state_->mutex);
        const bool done = state_->cv.wait_for(lock, kOpenDeadline, [&] { return state_->open_done; });
        const bool ok = done && state_->open_ok;
        lock.unlock();
        if (!done) MELLO_LOG_WARN(TAG, "the camera did not open in time");
        if (!ok) stop();
        return ok;
    }

    void stop() override {
        if (!state_) return;
        {
            // No frame callback starts after this.
            std::lock_guard<std::mutex> lock(state_->callback_mutex);
            state_->on_frame = nullptr;
        }
        bool closed = false;
        {
            std::unique_lock<std::mutex> lock(state_->mutex);
            state_->stop_requested = true;
            state_->cv.notify_all();
            closed = state_->cv.wait_for(lock, kCloseDeadline + std::chrono::seconds(1), [&] { return state_->closed; });
        }
        if (thread_.joinable()) {
            if (closed) {
                thread_.join();
            } else {
                // The driver holds the thread. It ends by itself when the
                // driver returns; it holds the state block, so nothing dangles.
                MELLO_LOG_ERROR(TAG, "the camera did not close in time; its thread is left to end");
                thread_.detach();
            }
        }
        failed_after_stop_ = state_->failed.load();
        state_.reset();
    }

    bool failed() const override { return state_ ? state_->failed.load() : failed_after_stop_; }
    const char* backend_name() const override { return "media-foundation"; }

private:
    std::string device_id_;
    std::shared_ptr<MfState> state_;
    std::thread thread_;
    bool failed_after_stop_ = false;
};

}  // namespace

std::vector<CameraDevice> enumerate_platform_cameras() {
    std::vector<CameraDevice> out;
    // On a thread of its own: the caller's COM apartment is not ours to set.
    std::thread worker([&out] {
        MfScope scope;
        if (!scope.mf) return;
        DeviceList devices;
        if (!list_devices(devices)) return;
        for (UINT32 i = 0; i < devices.count; ++i) {
            CameraDevice device;
            device.id = device_string(devices.items[i], MF_DEVSOURCE_ATTRIBUTE_SOURCE_TYPE_VIDCAP_SYMBOLIC_LINK);
            device.name = device_string(devices.items[i], MF_DEVSOURCE_ATTRIBUTE_FRIENDLY_NAME);
            if (device.id.empty()) continue;
            if (device.name.empty()) device.name = "Camera";
            out.push_back(std::move(device));
        }
    });
    worker.join();
    return out;
}

std::unique_ptr<CameraSource> create_platform_camera(const std::string& id) {
    return std::make_unique<MfCamera>(id);
}

}  // namespace mello::video
#endif
