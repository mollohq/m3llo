// Whole-screen capture (desktop duplication) against the encoder: does the
// wait for the next desktop image hold a lock that the encoder needs?
// 12-STREAMING.md 3.1 has the finding. This probe is how it was measured, and
// how to measure it again on a GPU that the lab does not have (AMD, Intel).
//
// It needs a session with a monitor. An SSH session has none: the probe then
// prints "no output" and exits with 2. On Windows start it in the console
// session (a one-time `schtasks /it` task).
//
//   mello_screen_capture_wait_probe --case pipeline [--motion | --still] [--source window]
//       The real stream host (VideoPipeline) on monitor 0 for --seconds.
//       Exit 0: the stream held its budget. Exit 1: it did not.
//   mello_screen_capture_wait_probe --case lock [--own-device]
//       A thread waits in AcquireNextFrame. The main thread times
//       ID3D11Multithread::Enter() on the encoder's device.
//   mello_screen_capture_wait_probe --case encode [--own-device] [--poll]
//       A thread waits in AcquireNextFrame. The main thread encodes one still
//       NV12 picture at --fps and times each encoder call.
//
//   --own-device    duplication on a second D3D11 device of the same adapter
//   --poll          AcquireNextFrame with timeout 0, Sleep(1) outside the call
//   --motion        a small window that repaints, so the desktop changes at
//                   the refresh rate
//   --still         a black window over the whole primary monitor, so the
//                   desktop does not change: the stream is keepalive pictures
//   --timeout-ms N  the AcquireNextFrame wait (default 34, as the capture)
//   --seconds N     length of the measurement (default 6)
//   --monitor N     output index on the video adapter (default 0)
//   --fps N         stream and encode rate (default 60)
//
// Windows only. Not a test: nothing runs it in ctest.

#include "util/log.hpp"
#include "video/encoder_factory.hpp"
#include "video/graphics_device.hpp"
#include "video/video_pipeline.hpp"

#include <d3d11.h>
#include <d3d11_4.h>
#include <dxgi1_2.h>
#include <intrin.h>
#include <windows.h>
#include <psapi.h>
#include <wrl/client.h>

#include <algorithm>
#include <atomic>
#include <chrono>
#include <cstdint>
#include <cstdio>
#include <cstring>
#include <mutex>
#include <string>
#include <thread>
#include <vector>

using Microsoft::WRL::ComPtr;
using namespace mello::video;

namespace {

using Clock = std::chrono::steady_clock;

double ms_since(Clock::time_point t0) {
    return std::chrono::duration<double, std::milli>(Clock::now() - t0).count();
}

uint64_t steady_us() {
    return static_cast<uint64_t>(std::chrono::duration_cast<std::chrono::microseconds>(
                                     Clock::now().time_since_epoch())
                                     .count());
}

struct Series {
    std::vector<double> v;
    void add(double x) { v.push_back(x); }
    size_t n() const { return v.size(); }
    double mean() const {
        if (v.empty()) return 0.0;
        double s = 0.0;
        for (double x : v) s += x;
        return s / static_cast<double>(v.size());
    }
    double pct(double p) const {
        if (v.empty()) return 0.0;
        std::vector<double> s = v;
        std::sort(s.begin(), s.end());
        const size_t i = std::min(s.size() - 1, static_cast<size_t>(p * static_cast<double>(s.size())));
        return s[i];
    }
    double max() const { return v.empty() ? 0.0 : *std::max_element(v.begin(), v.end()); }
};

struct Args {
    std::string kase = "pipeline";
    std::string source = "monitor";
    bool own_device = false;
    bool poll = false;
    bool motion = false;
    bool still = false;
    uint32_t timeout_ms = 34;
    uint32_t seconds = 6;
    uint32_t monitor = 0;
    uint32_t fps = 60;
};

// CPU time of a thread from its cycle counter. The tick-based thread times of
// Windows read zero for a thread that wakes for less than a tick.
struct CycleClock {
    uint64_t tsc0 = 0;
    LARGE_INTEGER qpc0{};
    void start() {
        tsc0 = __rdtsc();
        QueryPerformanceCounter(&qpc0);
    }
    double cycles_per_ms() const {
        LARGE_INTEGER now{}, freq{};
        QueryPerformanceCounter(&now);
        QueryPerformanceFrequency(&freq);
        const double ms = static_cast<double>(now.QuadPart - qpc0.QuadPart) * 1000.0 /
                          static_cast<double>(freq.QuadPart);
        return ms > 0.0 ? static_cast<double>(__rdtsc() - tsc0) / ms : 1.0;
    }
};

uint64_t thread_cycles(HANDLE thread) {
    ULONG64 c = 0;
    QueryThreadCycleTime(thread, &c);
    return c;
}

double process_private_mb() {
    PROCESS_MEMORY_COUNTERS_EX pmc{};
    pmc.cb = sizeof(pmc);
    if (!K32GetProcessMemoryInfo(GetCurrentProcess(), reinterpret_cast<PROCESS_MEMORY_COUNTERS*>(&pmc),
                                 sizeof(pmc))) {
        return 0.0;
    }
    return static_cast<double>(pmc.PrivateUsage) / (1024.0 * 1024.0);
}

double process_cpu_ms() {
    FILETIME c{}, e{}, k{}, u{};
    GetProcessTimes(GetCurrentProcess(), &c, &e, &k, &u);
    const uint64_t kk = (static_cast<uint64_t>(k.dwHighDateTime) << 32) | k.dwLowDateTime;
    const uint64_t uu = (static_cast<uint64_t>(u.dwHighDateTime) << 32) | u.dwLowDateTime;
    return static_cast<double>(kk + uu) / 10000.0;
}

// A window that repaints as fast as it can. The desktop then changes at every
// refresh, which is the "moving screen" of the measurements. With `repaint`
// off it paints once: over the whole monitor that is the "still screen".
class MotionWindow {
public:
    void start(int w, int h, bool tool_window, bool repaint = true) {
        w_ = w;
        h_ = h;
        tool_ = tool_window;
        repaint_ = repaint;
        running_ = true;
        thread_ = std::thread([this] { run(); });
        while (!ready_.load()) Sleep(5);
    }
    void stop() {
        running_ = false;
        if (thread_.joinable()) thread_.join();
    }
    HWND hwnd() const { return hwnd_; }
    double cpu_ms(const CycleClock& clock) const {
        return static_cast<double>(cycles_.load()) / clock.cycles_per_ms();
    }

private:
    void run() {
        WNDCLASSW wc{};
        wc.lpfnWndProc = DefWindowProcW;
        wc.hInstance = GetModuleHandleW(nullptr);
        wc.lpszClassName = L"MelloScreenCaptureWaitProbe";
        RegisterClassW(&wc);
        const DWORD ex = WS_EX_TOPMOST | WS_EX_NOACTIVATE | (tool_ ? WS_EX_TOOLWINDOW : 0);
        const int at = repaint_ ? 60 : 0;
        hwnd_ = CreateWindowExW(ex, wc.lpszClassName, L"m3llo capture probe", WS_POPUP, at, at, w_, h_,
                                nullptr, nullptr, wc.hInstance, nullptr);
        ShowWindow(hwnd_, SW_SHOWNOACTIVATE);
        ready_ = true;
        const uint64_t c0 = thread_cycles(GetCurrentThread());
        int tick = 0;
        while (running_.load()) {
            MSG msg{};
            while (PeekMessageW(&msg, nullptr, 0, 0, PM_REMOVE)) DispatchMessageW(&msg);
            if (!repaint_ && tick >= 3) {
                Sleep(20);
                continue;
            }
            HDC dc = GetDC(hwnd_);
            RECT all{0, 0, w_, h_};
            HBRUSH bg = CreateSolidBrush(RGB(20 + (tick * 3) % 60, 24, 28));
            FillRect(dc, &all, bg);
            DeleteObject(bg);
            if (repaint_) {
                const int x = (tick * 7) % std::max(1, w_ - 40);
                RECT bar{x, 0, x + 40, h_};
                HBRUSH fg = CreateSolidBrush(RGB(255, 69, 58));
                FillRect(dc, &bar, fg);
                DeleteObject(fg);
            }
            ReleaseDC(hwnd_, dc);
            ++tick;
            Sleep(2);
            cycles_.store(thread_cycles(GetCurrentThread()) - c0);
        }
        DestroyWindow(hwnd_);
    }

    int w_ = 0, h_ = 0;
    bool tool_ = true;
    bool repaint_ = true;
    HWND hwnd_ = nullptr;
    std::thread thread_;
    std::atomic<bool> running_{false};
    std::atomic<bool> ready_{false};
    std::atomic<uint64_t> cycles_{0};
};

ComPtr<ID3D11Device> second_device_on_adapter_of(ID3D11Device* first) {
    ComPtr<IDXGIDevice> dxgi;
    ComPtr<IDXGIAdapter> adapter;
    if (FAILED(first->QueryInterface(IID_PPV_ARGS(&dxgi))) || FAILED(dxgi->GetAdapter(&adapter))) {
        return nullptr;
    }
    ComPtr<ID3D11Device> device;
    const D3D_FEATURE_LEVEL levels[] = {D3D_FEATURE_LEVEL_11_1, D3D_FEATURE_LEVEL_11_0};
    if (FAILED(D3D11CreateDevice(adapter.Get(), D3D_DRIVER_TYPE_UNKNOWN, nullptr,
                                 D3D11_CREATE_DEVICE_BGRA_SUPPORT, levels, 2, D3D11_SDK_VERSION,
                                 &device, nullptr, nullptr))) {
        return nullptr;
    }
    return device;
}

// 0: ok. 2: this session has no such output.
int duplicate_output(ID3D11Device* device, uint32_t monitor, ComPtr<IDXGIOutputDuplication>& out) {
    ComPtr<IDXGIDevice> dxgi;
    ComPtr<IDXGIAdapter> adapter;
    ComPtr<IDXGIOutput> output;
    ComPtr<IDXGIOutput1> output1;
    if (FAILED(device->QueryInterface(IID_PPV_ARGS(&dxgi))) || FAILED(dxgi->GetAdapter(&adapter))) {
        return 1;
    }
    if (FAILED(adapter->EnumOutputs(monitor, &output)) || FAILED(output.As(&output1))) {
        std::printf("no output %u in this session (an SSH session has no monitor)\n", monitor);
        return 2;
    }
    const HRESULT hr = output1->DuplicateOutput(device, &out);
    if (FAILED(hr)) {
        std::printf("DuplicateOutput failed: hr=0x%08lX\n", static_cast<unsigned long>(hr));
        return 2;
    }
    return 0;
}

// The capture thread of the raw cases: it only waits for desktop images.
struct Waiter {
    ComPtr<IDXGIOutputDuplication> dup;
    uint32_t timeout_ms = 34;
    bool poll = false;
    std::atomic<bool> running{false};
    std::thread thread;

    uint64_t calls = 0, timeouts = 0, frames = 0, errors = 0;
    double in_call_ms = 0.0, max_call_ms = 0.0;
    uint64_t cycles = 0;
    Series present_delay_ms;

    void start() {
        running = true;
        thread = std::thread([this] { run(); });
    }
    void stop() {
        running = false;
        if (thread.joinable()) thread.join();
    }
    void run() {
        const uint64_t c0 = thread_cycles(GetCurrentThread());
        LARGE_INTEGER freq{};
        QueryPerformanceFrequency(&freq);
        while (running.load()) {
            ComPtr<IDXGIResource> resource;
            DXGI_OUTDUPL_FRAME_INFO info{};
            const auto t0 = Clock::now();
            const HRESULT hr = dup->AcquireNextFrame(poll ? 0 : timeout_ms, &info, &resource);
            const double call = ms_since(t0);
            ++calls;
            in_call_ms += call;
            max_call_ms = std::max(max_call_ms, call);
            if (hr == DXGI_ERROR_WAIT_TIMEOUT) {
                ++timeouts;
                if (poll) Sleep(1);
                continue;
            }
            if (FAILED(hr)) {
                ++errors;
                break;
            }
            if (info.LastPresentTime.QuadPart != 0) {
                ++frames;
                LARGE_INTEGER now{};
                QueryPerformanceCounter(&now);
                present_delay_ms.add(static_cast<double>(now.QuadPart - info.LastPresentTime.QuadPart) *
                                     1000.0 / static_cast<double>(freq.QuadPart));
            }
            dup->ReleaseFrame();
        }
        cycles = thread_cycles(GetCurrentThread()) - c0;
    }
};

void print_waiter(const Waiter& w, double seconds, const CycleClock& clock) {
    std::printf(
        "  capture thread: acquire calls/s=%.0f timeouts/s=%.0f frames/s=%.1f in_call=%.0f ms/s "
        "max_call=%.1f ms cpu=%.2f ms/s present_to_acquire p50=%.2f p95=%.2f ms errors=%llu\n",
        static_cast<double>(w.calls) / seconds, static_cast<double>(w.timeouts) / seconds,
        static_cast<double>(w.frames) / seconds, w.in_call_ms / seconds, w.max_call_ms,
        static_cast<double>(w.cycles) / clock.cycles_per_ms() / seconds, w.present_delay_ms.pct(0.5),
        w.present_delay_ms.pct(0.95), static_cast<unsigned long long>(w.errors));
}

struct RawSetup {
    GraphicsDevice enc_device{};
    ComPtr<ID3D11Device> dup_device;
    ComPtr<ID3D11Multithread> lock;
    Waiter waiter;
};

int setup_raw(const Args& a, RawSetup& s) {
    s.enc_device = create_d3d11_device();
    if (!s.enc_device.handle) {
        std::printf("no D3D11 device\n");
        return 1;
    }
    ComPtr<ID3D11DeviceContext> ctx;
    s.enc_device.d3d11()->GetImmediateContext(&ctx);
    ctx.As(&s.lock);
    if (a.own_device) {
        s.dup_device = second_device_on_adapter_of(s.enc_device.d3d11());
        if (!s.dup_device) {
            std::printf("no second device\n");
            return 1;
        }
    } else {
        s.dup_device = s.enc_device.d3d11();
    }
    const int rc = duplicate_output(s.dup_device.Get(), a.monitor, s.waiter.dup);
    if (rc != 0) return rc;
    s.waiter.timeout_ms = a.timeout_ms;
    s.waiter.poll = a.poll;
    return 0;
}

void describe(const Args& a) {
    std::printf("case=%s source=%s device=%s wait=%s screen=%s seconds=%u\n", a.kase.c_str(),
                a.source.c_str(), a.own_device ? "own" : "shared",
                a.poll ? "poll(0 ms + Sleep 1)" : (std::to_string(a.timeout_ms) + " ms").c_str(),
                a.motion ? "moving" : (a.still ? "still" : "as it is"), a.seconds);
}

int run_lock(const Args& a) {
    RawSetup s;
    const int rc = setup_raw(a, s);
    if (rc != 0) return rc;
    if (!s.lock) {
        std::printf("no ID3D11Multithread\n");
        return 1;
    }
    CycleClock clock;
    clock.start();
    s.waiter.start();
    Series enter_ms;
    const auto t0 = Clock::now();
    while (ms_since(t0) < a.seconds * 1000.0) {
        const auto e0 = Clock::now();
        s.lock->Enter();
        enter_ms.add(ms_since(e0));
        s.lock->Leave();
        std::this_thread::sleep_for(std::chrono::milliseconds(5));
    }
    const double seconds = ms_since(t0) / 1000.0;
    s.waiter.stop();
    describe(a);
    std::printf("  Enter() of the encoder device: n=%zu mean=%.2f p50=%.2f p95=%.2f max=%.2f ms\n",
                enter_ms.n(), enter_ms.mean(), enter_ms.pct(0.5), enter_ms.pct(0.95), enter_ms.max());
    print_waiter(s.waiter, seconds, clock);
    s.waiter.dup.Reset();
    s.dup_device.Reset();
    s.lock.Reset();
    s.enc_device.d3d11()->Release();
    return 0;
}

int run_encode(const Args& a) {
    RawSetup s;
    const int rc = setup_raw(a, s);
    if (rc != 0) return rc;

    EncoderConfig cfg{};
    cfg.width = 1728;
    cfg.height = 720;
    cfg.fps = a.fps;
    cfg.bitrate_kbps = 6000;
    cfg.keyframe_interval = a.fps * 4;
    auto encoder = create_best_encoder(s.enc_device, cfg);
    if (!encoder) {
        std::printf("no hardware encoder\n");
        return 1;
    }

    D3D11_TEXTURE2D_DESC desc{};
    desc.Width = cfg.width;
    desc.Height = cfg.height;
    desc.MipLevels = 1;
    desc.ArraySize = 1;
    desc.Format = DXGI_FORMAT_NV12;
    desc.SampleDesc.Count = 1;
    desc.Usage = D3D11_USAGE_DEFAULT;
    desc.BindFlags = D3D11_BIND_RENDER_TARGET;
    ComPtr<ID3D11Texture2D> picture;
    if (FAILED(s.enc_device.d3d11()->CreateTexture2D(&desc, nullptr, &picture))) {
        std::printf("no NV12 texture\n");
        return 1;
    }

    // Warm up before the wait starts, so the first-frame costs are out.
    for (int i = 0; i < 5; ++i) {
        EncodedPacket p{};
        encoder->encode(picture.Get(), p);
    }

    CycleClock clock;
    clock.start();
    s.waiter.start();
    Series call_ms, submit_ms, wait_ms, fetch_ms;
    uint64_t failed = 0;
    const auto t0 = Clock::now();
    auto next = t0;
    const auto interval = std::chrono::microseconds(1'000'000 / a.fps);
    while (ms_since(t0) < a.seconds * 1000.0) {
        EncodedPacket p{};
        const auto e0 = Clock::now();
        const bool ok = encoder->encode(picture.Get(), p);
        call_ms.add(ms_since(e0));
        if (!ok) ++failed;
        EncodePhaseTiming ph{};
        encoder->get_phase_timing(ph);
        submit_ms.add(ph.submit_ms);
        wait_ms.add(ph.wait_ms);
        fetch_ms.add(ph.lock_ms);
        next += interval;
        if (next < Clock::now()) next = Clock::now();
        std::this_thread::sleep_until(next);
    }
    const double seconds = ms_since(t0) / 1000.0;
    s.waiter.stop();
    describe(a);
    std::printf("  encoder=%s\n", encoder->name());
    std::printf("  encode call: %.1f per s, mean=%.2f p95=%.2f max=%.2f ms (submit %.2f, GPU wait %.2f, "
                "result fetch %.2f) failed=%llu\n",
                static_cast<double>(call_ms.n()) / seconds, call_ms.mean(), call_ms.pct(0.95),
                call_ms.max(), submit_ms.mean(), wait_ms.mean(), fetch_ms.mean(),
                static_cast<unsigned long long>(failed));
    print_waiter(s.waiter, seconds, clock);
    encoder->shutdown();
    encoder.reset();
    picture.Reset();
    s.waiter.dup.Reset();
    s.dup_device.Reset();
    s.lock.Reset();
    s.enc_device.d3d11()->Release();
    return 0;
}

int run_pipeline(const Args& a, MotionWindow& motion) {
    VideoPipeline pipeline;
    if (!pipeline.init_device()) {
        std::printf("no D3D11 device\n");
        return 1;
    }
    if (!pipeline.encoder_available()) {
        std::printf("no hardware encoder\n");
        return 1;
    }

    CaptureSourceDesc source{};
    if (a.source == "window") {
        source.mode = CaptureMode::Window;
        source.hwnd = motion.hwnd();
    } else {
        source.mode = CaptureMode::Monitor;
        source.monitor_index = a.monitor;
    }
    PipelineConfig cfg{};
    cfg.width = 1280;
    cfg.height = 720;
    cfg.fps = a.fps;
    cfg.bitrate_kbps = 6000;

    std::mutex mu;
    uint64_t packets = 0;
    Series delay_ms;  // capture time to the encoded packet
    const bool started = pipeline.start_host(
        source, cfg, [&](const uint8_t*, size_t, bool, uint64_t ts) {
            const uint64_t now = steady_us();
            std::lock_guard<std::mutex> lock(mu);
            ++packets;
            delay_ms.add(now > ts ? static_cast<double>(now - ts) / 1000.0 : 0.0);
        });
    if (!started) {
        // An SSH session has no monitor, so the monitor source cannot start.
        std::printf("the stream host did not start (no output in this session?)\n");
        return 2;
    }
    uint32_t enc_w = 0, enc_h = 0;
    pipeline.get_host_resolution(enc_w, enc_h);

    // The first seconds hold the start-up costs; the overload rule itself
    // ignores a window under 60 frames.
    const double warmup_s = 2.0;
    CycleClock clock;
    Series encode_ms, submit_ms, wait_ms, fetch_ms, convert_ms;
    double worst_mean_ms = 0.0;
    uint64_t packets0 = 0, captured0 = 0, idle0 = 0;
    double cpu0 = 0.0, motion_cpu0 = 0.0;
    bool measuring = false;
    const auto t0 = Clock::now();
    auto t_measure = t0;
    auto next_line = t0 + std::chrono::seconds(1);
    uint64_t line_packets = 0;
    VideoPipeline::HostTelemetry tel{};
    while (ms_since(t0) < (warmup_s + a.seconds) * 1000.0) {
        std::this_thread::sleep_for(std::chrono::milliseconds(10));
        pipeline.get_host_telemetry(tel);
        if (!measuring && ms_since(t0) >= warmup_s * 1000.0) {
            measuring = true;
            t_measure = Clock::now();
            clock.start();
            cpu0 = process_cpu_ms();
            motion_cpu0 = a.motion ? motion.cpu_ms(clock) : 0.0;
            captured0 = tel.frames_captured;
            idle0 = tel.idle_repeat_frames;
            std::lock_guard<std::mutex> lock(mu);
            packets0 = packets;
            delay_ms = Series{};
        }
        if (measuring) {
            encode_ms.add(tel.encode_ms);
            submit_ms.add(tel.encode_submit_ms);
            wait_ms.add(tel.encode_wait_ms);
            fetch_ms.add(tel.encode_lock_ms);
            convert_ms.add(tel.convert_ms);
            worst_mean_ms = std::max(worst_mean_ms, static_cast<double>(tel.encode_ms_mean));
        }
        if (Clock::now() >= next_line) {
            next_line += std::chrono::seconds(1);
            uint64_t now_packets = 0;
            {
                std::lock_guard<std::mutex> lock(mu);
                now_packets = packets;
            }
            std::printf("  t=%2.0fs packets/s=%llu encode_mean=%.1f ms (submit %.1f, GPU wait %.1f, fetch %.1f) "
                        "tier=%d drops=%llu\n",
                        ms_since(t0) / 1000.0, static_cast<unsigned long long>(now_packets - line_packets),
                        tel.encode_ms_mean, tel.encode_submit_ms, tel.encode_wait_ms, tel.encode_lock_ms,
                        tel.encoder_cost_tier, static_cast<unsigned long long>(tel.encode_queue_drops));
            line_packets = now_packets;
        }
    }
    const double seconds = ms_since(t_measure) / 1000.0;
    pipeline.get_host_telemetry(tel);
    const double cpu_ms = process_cpu_ms() - cpu0;
    const double motion_cpu_ms = a.motion ? motion.cpu_ms(clock) - motion_cpu0 : 0.0;
    uint64_t packets1 = 0;
    Series delays;
    {
        std::lock_guard<std::mutex> lock(mu);
        packets1 = packets;
        delays = delay_ms;
    }
    const double private_mb = process_private_mb();
    const std::string backend = tel.capture_backend;
    const std::string encoder_name = tel.encoder_name;
    const std::string gpu = tel.gpu_name;
    pipeline.stop_host();

    const double fps = static_cast<double>(packets1 - packets0) / seconds;
    const double captured = static_cast<double>(tel.frames_captured - captured0) / seconds;
    const double idle = static_cast<double>(tel.idle_repeat_frames - idle0) / seconds;
    describe(a);
    std::printf("  gpu=\"%s\" encoder=%s backend=%s encode size=%ux%u at %u fps\n", gpu.c_str(),
                encoder_name.c_str(), backend.c_str(), enc_w, enc_h, a.fps);
    std::printf("  stream: %.1f packets/s (captured %.1f/s, keepalive %.1f/s), cost tier %d, queue drops %llu\n",
                fps, captured, idle, tel.encoder_cost_tier,
                static_cast<unsigned long long>(tel.encode_queue_drops));
    std::printf("  encode call: mean=%.2f p95=%.2f max=%.2f ms (submit %.2f, GPU wait %.2f, result fetch %.2f), "
                "worst running mean %.2f ms, convert %.2f ms\n",
                encode_ms.mean(), encode_ms.pct(0.95), encode_ms.max(), submit_ms.mean(), wait_ms.mean(),
                fetch_ms.mean(), worst_mean_ms, convert_ms.mean());
    std::printf("  capture to packet: p50=%.2f p95=%.2f max=%.2f ms\n", delays.pct(0.5), delays.pct(0.95),
                delays.max());
    std::printf("  process cpu: %.1f ms/s (the moving window's own thread: %.1f ms/s), private memory %.1f MB\n",
                cpu_ms / seconds, motion_cpu_ms / seconds, private_mb);

    // The budget: the rule of VideoPipeline::encoder_is_overloaded (mean
    // encode time under 80 % of the frame interval), no cost tier given up,
    // and a frame rate that fits the screen. A still screen must still send
    // its keepalive pictures (2 per second).
    const double budget_ms = 0.8 * 1000.0 / a.fps;
    const double want_fps = a.motion ? (a.source == "window" ? 0.7 : 0.9) * a.fps : 1.5;
    bool pass = true;
    if (tel.encoder_cost_tier != 0) {
        std::printf("  FAIL: the encoder gave up cost tier %d\n", tel.encoder_cost_tier);
        pass = false;
    }
    if (worst_mean_ms >= budget_ms) {
        std::printf("  FAIL: mean encode time %.1f ms is over the budget of %.1f ms\n", worst_mean_ms,
                    budget_ms);
        pass = false;
    }
    if (fps < want_fps) {
        std::printf("  FAIL: %.1f packets/s is under %.1f\n", fps, want_fps);
        pass = false;
    }
    if (a.still && idle < 1.5) {
        std::printf("  FAIL: %.1f keepalive pictures per second is under 1.5\n", idle);
        pass = false;
    }
    std::printf("  %s\n", pass ? "PASS" : "FAILED");
    return pass ? 0 : 1;
}

}  // namespace

int main(int argc, char** argv) {
    Args a;
    for (int i = 1; i < argc; ++i) {
        const std::string k = argv[i];
        auto value = [&]() -> const char* { return i + 1 < argc ? argv[++i] : ""; };
        if (k == "--case") a.kase = value();
        else if (k == "--source") a.source = value();
        else if (k == "--own-device") a.own_device = true;
        else if (k == "--poll") a.poll = true;
        else if (k == "--motion") a.motion = true;
        else if (k == "--still") a.still = true;
        else if (k == "--timeout-ms") a.timeout_ms = static_cast<uint32_t>(std::atoi(value()));
        else if (k == "--seconds") a.seconds = static_cast<uint32_t>(std::atoi(value()));
        else if (k == "--monitor") a.monitor = static_cast<uint32_t>(std::atoi(value()));
        else if (k == "--fps") a.fps = static_cast<uint32_t>(std::atoi(value()));
        else {
            std::printf("unknown argument %s\n", k.c_str());
            return 64;
        }
    }
    if (a.fps == 0 || a.seconds == 0) return 64;
    std::setvbuf(stdout, nullptr, _IONBF, 0);

    MotionWindow motion;
    const bool window_source = a.kase == "pipeline" && a.source == "window";
    if (window_source) a.motion = true;
    if (a.motion) {
        // The window source streams this window, so it has a stream's size.
        if (window_source) motion.start(1280, 720, false);
        else motion.start(320, 180, true);
    } else if (a.still) {
        motion.start(GetSystemMetrics(SM_CXSCREEN), GetSystemMetrics(SM_CYSCREEN), true, false);
    }

    int rc = 64;
    if (a.kase == "lock") rc = run_lock(a);
    else if (a.kase == "encode") rc = run_encode(a);
    else if (a.kase == "pipeline") rc = run_pipeline(a, motion);
    else std::printf("unknown case %s\n", a.kase.c_str());

    if (a.motion || a.still) motion.stop();
    return rc;
}
