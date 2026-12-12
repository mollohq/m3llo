// Facecam cost probe (Windows). Not a test: a tool that prints numbers.
//
// It runs the real stream host (convert, encode) on a made-up game picture
// and turns the camera on and off, with a moving and with a still game
// picture. For each phase it prints the encoded frame rate, the convert and
// encode times, the process CPU, the process RAM and the GPU use.
//
// The picture dump decodes in this process and so adds to its RAM: take the
// numbers from a run without --dump-dir.
//
//   mello_facecam_probe [--seconds 20] [--width 1920] [--height 1080]
//                       [--fps 60] [--bitrate 8000] [--real-camera]
//                       [--no-detector] [--dump-dir <dir>] [--camera-height 540]
//                       [--size s|m|l]
//   mello_facecam_probe --ram-steps [--camera-height 540]
//   mello_facecam_probe --control      (the same phases, the camera never on)
//
// Without --real-camera the camera is the test pattern (960x540, 30 fps),
// and the OS face detector reads its frames, so its cost is in the numbers.
// With --dump-dir, one decoded picture per camera phase is written as a BMP.

#ifdef _WIN32

#include "facecam_test_support.hpp"

#include <dxgi1_4.h>
#include <pdh.h>
#include <pdhmsg.h>
#include <psapi.h>

#include <cstdlib>
#include <string>
#include <vector>

#include "util/log.hpp"
#include "video/camera_feed.hpp"
#include "video/video_preprocessor.hpp"

#pragma comment(lib, "pdh.lib")
#pragma comment(lib, "psapi.lib")

using namespace facecam_test;

namespace {

// PROCESS_MEMORY_COUNTERS_EX2 (Windows 10 22H2 and later), spelled out so an
// older SDK builds too.
struct MemoryCountersEx2 {
    DWORD cb;
    DWORD PageFaultCount;
    SIZE_T PeakWorkingSetSize;
    SIZE_T WorkingSetSize;
    SIZE_T QuotaPeakPagedPoolUsage;
    SIZE_T QuotaPagedPoolUsage;
    SIZE_T QuotaPeakNonPagedPoolUsage;
    SIZE_T QuotaNonPagedPoolUsage;
    SIZE_T PagefileUsage;
    SIZE_T PeakPagefileUsage;
    SIZE_T PrivateUsage;
    SIZE_T PrivateWorkingSetSize;
    ULONG64 SharedCommitUsage;
};

struct Memory {
    double private_ws_mb = 0;  // the number of the RAM promise
    double commit_mb = 0;
    double working_set_mb = 0;
};

Memory read_memory() {
    Memory m;
    MemoryCountersEx2 c{};
    c.cb = sizeof(c);
    if (GetProcessMemoryInfo(GetCurrentProcess(), reinterpret_cast<PROCESS_MEMORY_COUNTERS*>(&c), sizeof(c))) {
        m.private_ws_mb = c.PrivateWorkingSetSize / 1048576.0;
        m.commit_mb = c.PrivateUsage / 1048576.0;
        m.working_set_mb = c.WorkingSetSize / 1048576.0;
    } else {
        PROCESS_MEMORY_COUNTERS_EX old{};
        old.cb = sizeof(old);
        if (GetProcessMemoryInfo(GetCurrentProcess(), reinterpret_cast<PROCESS_MEMORY_COUNTERS*>(&old),
                                 sizeof(old))) {
            m.commit_mb = old.PrivateUsage / 1048576.0;
            m.working_set_mb = old.WorkingSetSize / 1048576.0;
        }
    }
    return m;
}

double process_cpu_seconds() {
    FILETIME create, exit, kernel, user;
    if (!GetProcessTimes(GetCurrentProcess(), &create, &exit, &kernel, &user)) return 0;
    const auto to_s = [](const FILETIME& t) {
        return ((static_cast<uint64_t>(t.dwHighDateTime) << 32) | t.dwLowDateTime) / 1e7;
    };
    return to_s(kernel) + to_s(user);
}

// The video memory this process holds on the adapter with the most memory
// (the adapter libmello picks).
class VideoMemory {
public:
    VideoMemory() {
        Microsoft::WRL::ComPtr<IDXGIFactory1> factory;
        if (FAILED(CreateDXGIFactory1(IID_PPV_ARGS(&factory)))) return;
        SIZE_T best = 0;
        for (UINT i = 0;; ++i) {
            Microsoft::WRL::ComPtr<IDXGIAdapter1> adapter;
            if (factory->EnumAdapters1(i, &adapter) == DXGI_ERROR_NOT_FOUND) break;
            DXGI_ADAPTER_DESC1 desc{};
            adapter->GetDesc1(&desc);
            if (desc.Flags & DXGI_ADAPTER_FLAG_SOFTWARE) continue;
            if (desc.DedicatedVideoMemory > best) {
                best = desc.DedicatedVideoMemory;
                adapter.As(&adapter_);
            }
        }
    }
    double used_mb() const {
        if (!adapter_) return 0;
        DXGI_QUERY_VIDEO_MEMORY_INFO info{};
        if (FAILED(adapter_->QueryVideoMemoryInfo(0, DXGI_MEMORY_SEGMENT_GROUP_LOCAL, &info))) return 0;
        return info.CurrentUsage / 1048576.0;
    }

private:
    Microsoft::WRL::ComPtr<IDXGIAdapter3> adapter_;
};

// GPU engine use of this process, from the same counters Task Manager reads.
class GpuUse {
public:
    GpuUse() {
        if (PdhOpenQueryW(nullptr, 0, &query_) != ERROR_SUCCESS) return;
        wchar_t path[128];
        swprintf(path, 128, L"\\GPU Engine(pid_%lu_*)\\Utilization Percentage", GetCurrentProcessId());
        if (PdhAddEnglishCounterW(query_, path, 0, &counter_) != ERROR_SUCCESS) {
            counter_ = nullptr;
            return;
        }
        PdhCollectQueryData(query_);
    }
    ~GpuUse() {
        if (query_) PdhCloseQuery(query_);
    }
    /// Percent since the last call: all engines, and the video encode engine.
    void sample(double& all, double& encode) {
        all = encode = 0;
        if (!counter_) return;
        if (PdhCollectQueryData(query_) != ERROR_SUCCESS) return;
        DWORD bytes = 0, count = 0;
        if (PdhGetFormattedCounterArrayW(counter_, PDH_FMT_DOUBLE, &bytes, &count, nullptr) != PDH_MORE_DATA) return;
        std::vector<uint8_t> buffer(bytes);
        auto* items = reinterpret_cast<PDH_FMT_COUNTERVALUE_ITEM_W*>(buffer.data());
        if (PdhGetFormattedCounterArrayW(counter_, PDH_FMT_DOUBLE, &bytes, &count, items) != ERROR_SUCCESS) return;
        for (DWORD i = 0; i < count; ++i) {
            if (items[i].FmtValue.CStatus != ERROR_SUCCESS) continue;
            all += items[i].FmtValue.doubleValue;
            if (wcsstr(items[i].szName, L"engtype_VideoEncode")) encode += items[i].FmtValue.doubleValue;
        }
    }
    bool ok() const { return counter_ != nullptr; }

private:
    PDH_HQUERY query_ = nullptr;
    PDH_HCOUNTER counter_ = nullptr;
};

// --ram-steps: the private working set after each part of the camera draw is
// made, in a process that runs no stream. It shows which part costs what.
int ram_steps(uint32_t width, uint32_t height, uint32_t cam_w, uint32_t cam_h) {
    double last = 0;
    const auto mark = [&](const char* what) {
        const Memory m = read_memory();
        std::printf("  %-52s private ws %6.1f MB (%+5.1f)  commit %6.1f MB\n", what, m.private_ws_mb,
                    m.private_ws_mb - last, m.commit_mb);
        last = m.private_ws_mb;
    };
    mark("start");
    GraphicsDevice device = create_d3d11_device();
    if (!device.handle) return 1;
    mark("D3D11 device");
    {
        Microsoft::WRL::ComPtr<ID3D11Texture2D> game;
        std::vector<uint8_t> pixels(static_cast<size_t>(width) * height * 4, 0x60);
        D3D11_TEXTURE2D_DESC desc{};
        desc.Width = width;
        desc.Height = height;
        desc.MipLevels = 1;
        desc.ArraySize = 1;
        desc.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
        desc.SampleDesc.Count = 1;
        desc.Usage = D3D11_USAGE_DEFAULT;
        desc.BindFlags = D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE;
        D3D11_SUBRESOURCE_DATA data{pixels.data(), width * 4, 0};
        device.d3d11()->CreateTexture2D(&desc, &data, &game);
        pixels = {};
        Microsoft::WRL::ComPtr<ID3D11DeviceContext> context;
        device.d3d11()->GetImmediateContext(&context);
        VideoPreprocessor pre;
        if (!pre.initialize(device, width, height)) return 1;
        for (int i = 0; i < 120; ++i) {
            pre.convert(game.Get());
            context->Flush();
            std::this_thread::sleep_for(std::chrono::milliseconds(16));
        }
        mark("converter, 120 pictures with no camera");

        CameraFramePool pool;
        std::vector<std::shared_ptr<CameraFrame>> frames;
        for (int i = 0; i < 3; ++i) {
            frames.push_back(pool.take(cam_w, cam_h));
            fill_test_camera_frame(*frames.back(), i, 30, true);
            frames.back()->serial = i + 1;
            frames.back()->capture_us = 1000 + i;
        }
        std::printf("  camera frames: %ux%u\n", cam_w, cam_h);
        mark("3 camera frames in memory (NV12)");

        CameraOverlay overlay{};
        overlay.frame = frames[0].get();
        pre.convert(game.Get(), nullptr, &overlay);
        mark("first picture with the camera (shaders, textures)");
        // Paced as a stream is: 60 pictures per second. Without the pace
        // the driver queues every upload, and its queue is what grows.
        const auto paced = [&](int count, bool new_camera_frame, bool recompose) {
            for (int i = 0; i < count; ++i) {
                CameraFrame& f = *frames[i % 3];
                if (new_camera_frame && i % 2 == 0) {
                    f.serial += 10;
                    f.capture_us += 5000;
                }
                overlay.frame = new_camera_frame ? &f : frames[0].get();
                if (recompose) pre.recompose(&overlay);
                else pre.convert(game.Get(), nullptr, &overlay);
                // The encoder reads each picture, which sends the queued
                // work to the GPU. Nothing reads it here, so flush.
                context->Flush();
                std::this_thread::sleep_for(std::chrono::milliseconds(16));
            }
        };
        paced(300, false, false);
        mark("300 pictures, the same camera frame (draw only)");
        paced(300, true, false);
        mark("300 pictures, a new camera frame every second one");
        paced(300, true, true);
        mark("300 still pictures (recompose), new camera frames");
        paced(600, true, false);
        mark("600 more pictures with new camera frames");
        std::this_thread::sleep_for(std::chrono::seconds(2));
        mark("2 s later");
        pre.shutdown();
        mark("converter shut down");
    }
    device.d3d11()->Release();
    mark("device released");
    return 0;
}

struct Options {
    uint32_t seconds = 20;
    uint32_t width = 1920;
    uint32_t height = 1080;
    uint32_t fps = 60;
    uint32_t bitrate = 8000;
    bool real_camera = false;
    bool detector = true;
    bool ram_steps = false;
    bool quick = false;    // only: camera off, camera in the stream, camera off again
    bool control = false;  // every phase with the camera off: what the phases do by themselves
    uint32_t camera_height = kCameraHeight;
    CameraSize size = CameraSize::Medium;
    std::string dump_dir;
};

struct PhaseResult {
    std::string name;
    double fps = 0;
    double kbps = 0;
    double convert_ms = 0;
    double encode_ms = 0;
    double cpu_percent = 0;
    double gpu_all = 0;
    double gpu_encode = 0;
    Memory memory;
    double memory_peak_private = 0;
    double vram_mb = 0;
    uint64_t drops = 0;
    uint64_t camera_frames = 0;
    uint64_t tick_frames = 0;
    uint64_t idle_frames = 0;
    uint64_t detections = 0;
    double detect_ms = 0;
};

}  // namespace

int main(int argc, char** argv) {
    Options opt;
    for (int i = 1; i < argc; ++i) {
        const std::string a = argv[i];
        const auto next = [&]() -> const char* { return i + 1 < argc ? argv[++i] : "0"; };
        if (a == "--seconds") opt.seconds = static_cast<uint32_t>(std::atoi(next()));
        else if (a == "--width") opt.width = static_cast<uint32_t>(std::atoi(next()));
        else if (a == "--height") opt.height = static_cast<uint32_t>(std::atoi(next()));
        else if (a == "--fps") opt.fps = static_cast<uint32_t>(std::atoi(next()));
        else if (a == "--bitrate") opt.bitrate = static_cast<uint32_t>(std::atoi(next()));
        else if (a == "--real-camera") opt.real_camera = true;
        else if (a == "--no-detector") opt.detector = false;
        else if (a == "--control") opt.control = true;
        else if (a == "--quick") opt.quick = true;
        else if (a == "--size") {
            const std::string v = next();
            opt.size = v == "s" ? CameraSize::Small : v == "l" ? CameraSize::Large : CameraSize::Medium;
        }
        else if (a == "--ram-steps") opt.ram_steps = true;
        else if (a == "--camera-height") opt.camera_height = static_cast<uint32_t>(std::atoi(next())) & ~1u;
        else if (a == "--dump-dir") opt.dump_dir = next();
        else {
            std::fprintf(stderr, "unknown argument %s\n", a.c_str());
            return 2;
        }
    }

    const uint32_t cam_h = opt.camera_height;
    const uint32_t cam_w = (cam_h * 16 / 9) & ~1u;
    if (opt.ram_steps) return ram_steps(opt.width, opt.height, cam_w, cam_h);

    auto control = std::make_shared<SyntheticControl>();
    auto manager = make_synthetic_manager(opt.width, opt.height, 0xFF2A5A8C, control);
    if (!manager) {
        std::fprintf(stderr, "no D3D11 device\n");
        return 1;
    }
    VideoPipeline host;
    host.set_capture_manager_for_test(manager);
    manager.reset();
    PipelineConfig config{};
    config.width = opt.width;
    config.height = opt.height;
    config.fps = opt.fps;
    config.bitrate_kbps = opt.bitrate;
    PacketLog packets;
    CaptureSourceDesc desc{};
    desc.mode = CaptureMode::Monitor;
    desc.monitor_index = 0;
    if (!host.start_host(desc, config, packets.callback())) {
        std::fprintf(stderr, "the host did not start (no hardware encoder?)\n");
        return 1;
    }
    uint32_t enc_w = 0, enc_h = 0;
    host.get_host_resolution(enc_w, enc_h);
    VideoPipeline::HostTelemetry info;
    host.get_host_telemetry(info);
    std::printf("host: %ux%u at %u fps, %u kbps, encoder %s, gpu %s, camera %s %ux%u\n", enc_w, enc_h, opt.fps,
                opt.bitrate, info.encoder_name, info.gpu_name, opt.real_camera ? "real" : "test", cam_w, cam_h);

    auto feed = std::make_shared<CameraFeed>();
    feed->set_force_detector(opt.detector);
    host.set_camera_placement({CameraSpot::TopRight, opt.size});
    VideoMemory vram;
    GpuUse gpu;
    VideoPipeline viewer;  // decodes a picture for --dump-dir
    std::vector<PhaseResult> results;

    // `draw`: the camera goes into the stream picture. Without it the camera
    // is open and nothing uses its frames: the cost of the camera alone.
    const auto run_phase = [&](const char* name, bool moving, bool camera, bool follow, bool draw = true) {
        // (--control turns the camera off in every phase)
        control->moving.store(moving);
        if (opt.control) camera = false;
        if (camera) {
            feed->set_follow_head(follow);
            if (feed->state() != CameraState::Open) {
                const bool opened =
                    opt.real_camera ? feed->open(std::string())
                                    : feed->open_source(std::make_unique<TestPatternCamera>(cam_w, cam_h, 30, true));
                if (!opened) {
                    std::printf("phase %s: the camera did not open\n", name);
                }
            }
            host.set_camera(draw ? feed : nullptr);
        } else {
            host.set_camera(nullptr);
            feed->close();
        }
        std::this_thread::sleep_for(std::chrono::seconds(3));

        PhaseResult r;
        r.name = name;
        VideoPipeline::HostTelemetry t0;
        host.get_host_telemetry(t0);
        const uint64_t packets0 = packets.count();
        const uint64_t bytes0 = packets.bytes();
        const double cpu0 = process_cpu_seconds();
        const uint64_t detections0 = feed->detections();
        double ignore_a = 0, ignore_b = 0;
        gpu.sample(ignore_a, ignore_b);
        const auto start = std::chrono::steady_clock::now();

        double convert_sum = 0, private_sum = 0, commit_sum = 0, ws_sum = 0, vram_sum = 0;
        uint32_t samples = 0;
        while (std::chrono::steady_clock::now() - start < std::chrono::seconds(opt.seconds)) {
            std::this_thread::sleep_for(std::chrono::milliseconds(250));
            VideoPipeline::HostTelemetry t;
            host.get_host_telemetry(t);
            convert_sum += t.convert_ms;
            const Memory m = read_memory();
            private_sum += m.private_ws_mb;
            commit_sum += m.commit_mb;
            ws_sum += m.working_set_mb;
            r.memory_peak_private = std::max(r.memory_peak_private, m.private_ws_mb);
            vram_sum += vram.used_mb();
            ++samples;
        }
        const double wall = std::chrono::duration<double>(std::chrono::steady_clock::now() - start).count();
        VideoPipeline::HostTelemetry t1;
        host.get_host_telemetry(t1);
        gpu.sample(r.gpu_all, r.gpu_encode);
        r.fps = (packets.count() - packets0) / wall;
        r.kbps = (packets.bytes() - bytes0) * 8.0 / 1000.0 / wall;
        r.convert_ms = samples ? convert_sum / samples : 0;
        r.encode_ms = t1.encode_ms_mean;
        r.cpu_percent = (process_cpu_seconds() - cpu0) / wall * 100.0;
        r.memory.private_ws_mb = samples ? private_sum / samples : 0;
        r.memory.commit_mb = samples ? commit_sum / samples : 0;
        r.memory.working_set_mb = samples ? ws_sum / samples : 0;
        r.vram_mb = samples ? vram_sum / samples : 0;
        r.drops = t1.encode_queue_drops - t0.encode_queue_drops;
        r.camera_frames = t1.camera_frames - t0.camera_frames;
        r.tick_frames = t1.camera_tick_frames - t0.camera_tick_frames;
        r.idle_frames = t1.idle_repeat_frames - t0.idle_repeat_frames;
        r.detections = feed->detections() - detections0;
        r.detect_ms = feed->last_detect_ms();
        results.push_back(r);
        std::printf("phase %-28s fps %6.1f  convert %.2f ms  encode %.2f ms  cpu %5.1f %%  ram %.1f MB\n", name,
                    r.fps, r.convert_ms, r.encode_ms, r.cpu_percent, r.memory.private_ws_mb);
        std::fflush(stdout);

        if (camera && draw && !opt.dump_dir.empty()) {
            // A keyframe starts the group the decode needs.
            host.request_keyframe();
            std::this_thread::sleep_for(std::chrono::milliseconds(700));
            const Rgba picture = decode_last_picture(viewer, packets.group(), enc_w, enc_h);
            std::string file = opt.dump_dir + "/facecam-" + name + ".bmp";
            for (char& c : file) {
                if (c == ' ' || c == ',') c = '-';
            }
            std::printf("  picture: %s\n", save_bmp(file, picture) ? file.c_str() : "(no picture decoded)");
        }
    };

    // The encoder settles first: its cost tier can step down in the first
    // seconds of a stream, and that must not land inside a phase.
    run_phase("warm-up", true, false, false);
    results.clear();
    run_phase("moving camera off", true, false, false);
    if (!opt.quick) {
        run_phase("still camera off", false, false, false);
        run_phase("moving camera open, unused", true, true, false, false);
    }
    run_phase("moving camera on", true, true, false);
    if (!opt.quick) {
        run_phase("still camera on", false, true, false);
        run_phase("moving camera on follow", true, true, true);
        run_phase("still camera on follow", false, true, true);
    }
    run_phase("moving camera off again", true, false, false);

    host.set_camera(nullptr);
    feed->close();
    feed.reset();
    host.stop_host();
    // What stays in the process when the stream is over: the state the RAM
    // promise is about (in a voice call, no stream).
    std::this_thread::sleep_for(std::chrono::seconds(3));
    const Memory after = read_memory();

    std::printf("\n%-26s %7s %8s %8s %8s %7s %8s %8s %9s %9s %9s %8s %6s %6s %6s %5s %7s\n", "phase", "fps",
                "kbps", "conv ms", "enc ms", "cpu %", "gpu %", "gpuenc %", "priv MB", "peak MB", "commit MB",
                "vram MB", "drops", "cam", "ticks", "idle", "detect");
    for (const PhaseResult& r : results) {
        std::printf("%-26s %7.1f %8.0f %8.2f %8.2f %7.1f %8.1f %8.1f %9.1f %9.1f %9.1f %8.1f %6llu %6llu %6llu %5llu %4llu/%.0fms\n",
                    r.name.c_str(), r.fps, r.kbps, r.convert_ms, r.encode_ms, r.cpu_percent, r.gpu_all,
                    r.gpu_encode, r.memory.private_ws_mb, r.memory_peak_private, r.memory.commit_mb, r.vram_mb,
                    static_cast<unsigned long long>(r.drops), static_cast<unsigned long long>(r.camera_frames),
                    static_cast<unsigned long long>(r.tick_frames), static_cast<unsigned long long>(r.idle_frames),
                    static_cast<unsigned long long>(r.detections), r.detect_ms);
    }
    std::printf("after the stream ended: private ws %.1f MB, commit %.1f MB\n", after.private_ws_mb, after.commit_mb);
    if (!gpu.ok()) std::printf("(no GPU engine counters in this session: the gpu columns are 0)\n");
    return 0;
}

#else
int main() {
    return 0;
}
#endif
