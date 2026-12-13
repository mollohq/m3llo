// Facecam cost probe (macOS). Not a test: a tool that prints numbers.
//
// It runs the real stream host (VideoToolbox) on a made-up game picture and
// turns the camera on and off, with a moving and with a still game picture.
// For each phase it prints the encoded frame rate, the time the camera draw
// and the encode take, the process CPU and the process RAM.
//
// The picture dump decodes in this process and so adds to its RAM: take the
// numbers from a run without --dump-dir.
//
//   mello_facecam_probe [--seconds 20] [--width 1920] [--height 1080]
//                       [--fps 60] [--bitrate 8000] [--no-detector]
//                       [--dump-dir <dir>] [--size s|m|l] [--quick]
//                       [--real-camera [--camera <part of its name>]]
//   mello_facecam_probe --control      (the same phases, the camera never on)
//   mello_facecam_probe --list         (the cameras and the permission; opens none)
//   mello_facecam_probe --ask          (makes macOS show its camera question)
// --verbose prints the debug lines of the library (the formats of a camera).
//
// Without --real-camera the camera is the test pattern (960x540, 30 fps),
// and the OS face detector reads its frames, so its cost is in the numbers.
// With --real-camera the probe opens a camera only when macOS already
// allows it: it never asks by itself. --ask is the one way to ask.
// With --dump-dir, one decoded picture per camera phase is written as a BMP.

#ifdef __APPLE__

#include "facecam_test_support.hpp"

#include <mach/mach.h>
#include <sys/resource.h>

#include <cstdlib>
#include <string>
#include <vector>

#include "mello.h"
#include "util/log.hpp"
#include "video/camera_feed.hpp"

using namespace facecam_test;

namespace {

struct Memory {
    double footprint_mb = 0;  // what Activity Monitor shows as Memory
    double resident_mb = 0;
};

Memory read_memory() {
    Memory m;
    task_vm_info_data_t info{};
    mach_msg_type_number_t count = TASK_VM_INFO_COUNT;
    if (task_info(mach_task_self(), TASK_VM_INFO, reinterpret_cast<task_info_t>(&info), &count) == KERN_SUCCESS) {
        m.footprint_mb = info.phys_footprint / 1048576.0;
        m.resident_mb = info.resident_size / 1048576.0;
    }
    return m;
}

double process_cpu_seconds() {
    rusage usage{};
    if (getrusage(RUSAGE_SELF, &usage) != 0) return 0;
    const auto to_s = [](const timeval& t) { return t.tv_sec + t.tv_usec / 1e6; };
    return to_s(usage.ru_utime) + to_s(usage.ru_stime);
}

const char* permission_name(MelloCameraPermission p) {
    switch (p) {
        case MELLO_CAMERA_PERMISSION_GRANTED: return "allowed";
        case MELLO_CAMERA_PERMISSION_DENIED: return "not allowed (said no, or a policy)";
        default: return "not asked yet";
    }
}

struct Options {
    uint32_t seconds = 20;
    uint32_t width = 1920;
    uint32_t height = 1080;
    uint32_t fps = 60;
    uint32_t bitrate = 8000;
    bool real_camera = false;
    std::string camera_name;
    bool detector = true;
    bool quick = false;    // only: camera off, camera in the stream, camera off again
    bool control = false;  // every phase with the camera off: what the phases do by themselves
    bool list = false;
    bool ask = false;
    CameraSize size = CameraSize::Medium;
    CameraSpot spot = CameraSpot::TopRight;
    std::string dump_dir;
};

struct PhaseResult {
    std::string name;
    double fps = 0;
    double kbps = 0;
    double compose_ms = 0;
    double encode_ms = 0;
    double cpu_percent = 0;
    Memory memory;
    double memory_peak = 0;
    uint64_t drops = 0;
    uint64_t camera_frames = 0;
    uint64_t tick_frames = 0;
    uint64_t detections = 0;
    double detect_ms = 0;
    int cost_tier = 0;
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
        else if (a == "--camera") opt.camera_name = next();
        else if (a == "--no-detector") opt.detector = false;
        else if (a == "--control") opt.control = true;
        else if (a == "--quick") opt.quick = true;
        else if (a == "--list") opt.list = true;
        else if (a == "--verbose") mello::set_log_level(mello::LogLevel::Debug);
        else if (a == "--ask") opt.ask = true;
        else if (a == "--size") {
            const std::string v = next();
            opt.size = v == "s" ? CameraSize::Small : v == "l" ? CameraSize::Large : CameraSize::Medium;
        } else if (a == "--spot") {
            opt.spot = static_cast<CameraSpot>(std::clamp(std::atoi(next()), 0, 5));
        } else if (a == "--dump-dir") opt.dump_dir = next();
        else {
            std::fprintf(stderr, "unknown argument %s\n", a.c_str());
            return 2;
        }
    }

    if (opt.ask) {
        // The question of macOS. A person answers it; this tool only waits.
        static std::atomic<int> answer{-1};
        std::printf("camera permission before: %s\n", permission_name(mello_camera_permission_status()));
        mello_camera_request_permission([](void*, bool granted) { answer.store(granted ? 1 : 0); }, nullptr);
        for (int i = 0; i < 1200 && answer.load() < 0; ++i) {
            std::this_thread::sleep_for(std::chrono::milliseconds(100));
        }
        std::printf("camera permission after: %s\n", permission_name(mello_camera_permission_status()));
        return answer.load() == 1 ? 0 : 1;
    }

    const std::vector<CameraDevice> cameras = enumerate_cameras();
    if (opt.list || opt.real_camera) {
        std::printf("camera permission: %s\n", permission_name(mello_camera_permission_status()));
        std::printf("cameras: %zu\n", cameras.size());
        for (size_t i = 0; i < cameras.size(); ++i) {
            std::printf("  %zu  %s%s\n", i, cameras[i].name.c_str(), i == 0 ? "  (the first one)" : "");
        }
        if (opt.list) return 0;
    }
    std::string camera_id;
    if (opt.real_camera) {
        if (mello_camera_permission_status() != MELLO_CAMERA_PERMISSION_GRANTED) {
            std::fprintf(stderr, "the camera is not allowed for this program; run it with --ask first\n");
            return 3;
        }
        for (const CameraDevice& camera : cameras) {
            if (!opt.camera_name.empty() && camera.name.find(opt.camera_name) != std::string::npos) {
                camera_id = camera.id;
            }
        }
        if (!opt.camera_name.empty() && camera_id.empty()) {
            std::fprintf(stderr, "no camera with \"%s\" in its name\n", opt.camera_name.c_str());
            return 3;
        }
    }

    auto control = std::make_shared<SyntheticControl>();
    auto manager = make_synthetic_manager(opt.width, opt.height, 0xFF2A5A8C, control);
    if (!manager) {
        std::fprintf(stderr, "no capture source\n");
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
    std::printf("host: %ux%u source, %ux%u encoded at %u fps, %u kbps, encoder %s, camera %s\n", opt.width,
                opt.height, enc_w, enc_h, opt.fps, opt.bitrate, info.encoder_name,
                opt.real_camera ? "real" : "test pattern 960x540");

    auto feed = std::make_shared<CameraFeed>();
    feed->set_force_detector(opt.detector);
    host.set_camera_placement({opt.spot, opt.size});
    VideoPipeline viewer;  // decodes a picture for --dump-dir
    std::vector<PhaseResult> results;

    // `draw`: the camera goes into the stream picture. Without it the camera
    // is open and nothing uses its frames: the cost of the camera alone.
    const auto run_phase = [&](const char* name, bool moving, bool camera, bool follow, bool draw = true) {
        control->moving.store(moving);
        if (opt.control) camera = false;
        if (camera) {
            feed->set_follow_head(follow);
            if (feed->state() != CameraState::Open) {
                const bool opened = opt.real_camera
                                        ? feed->open(camera_id)
                                        : feed->open_source(std::make_unique<TestPatternCamera>(
                                              kCameraWidth, kCameraHeight, kCameraFps, true));
                if (!opened) std::printf("phase %s: the camera did not open\n", name);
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
        const auto start = std::chrono::steady_clock::now();

        double compose_sum = 0, footprint_sum = 0, resident_sum = 0;
        uint32_t samples = 0;
        while (std::chrono::steady_clock::now() - start < std::chrono::seconds(opt.seconds)) {
            std::this_thread::sleep_for(std::chrono::milliseconds(250));
            VideoPipeline::HostTelemetry t;
            host.get_host_telemetry(t);
            compose_sum += t.convert_ms;
            const Memory m = read_memory();
            footprint_sum += m.footprint_mb;
            resident_sum += m.resident_mb;
            r.memory_peak = std::max(r.memory_peak, m.footprint_mb);
            ++samples;
        }
        const double wall = std::chrono::duration<double>(std::chrono::steady_clock::now() - start).count();
        VideoPipeline::HostTelemetry t1;
        host.get_host_telemetry(t1);
        r.fps = (packets.count() - packets0) / wall;
        r.kbps = (packets.bytes() - bytes0) * 8.0 / 1000.0 / wall;
        r.compose_ms = samples ? compose_sum / samples : 0;
        r.encode_ms = t1.encode_ms_mean;
        r.cpu_percent = (process_cpu_seconds() - cpu0) / wall * 100.0;
        r.memory.footprint_mb = samples ? footprint_sum / samples : 0;
        r.memory.resident_mb = samples ? resident_sum / samples : 0;
        r.drops = t1.encode_queue_drops - t0.encode_queue_drops;
        r.camera_frames = t1.camera_frames - t0.camera_frames;
        r.tick_frames = t1.camera_tick_frames - t0.camera_tick_frames;
        r.detections = feed->detections() - detections0;
        r.detect_ms = feed->last_detect_ms();
        r.cost_tier = static_cast<int>(t1.encoder_cost_tier);
        results.push_back(r);
        std::printf("phase %-28s fps %6.1f  draw %.2f ms  encode %.2f ms  cpu %5.1f %%  ram %.1f MB\n", name,
                    r.fps, r.compose_ms, r.encode_ms, r.cpu_percent, r.memory.footprint_mb);
        std::fflush(stdout);

        if (camera && draw && !opt.dump_dir.empty()) {
            // A keyframe starts the group the decode needs.
            host.request_keyframe();
            if (!moving) control->poke.store(true);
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

    std::printf("\n%-28s %7s %8s %8s %8s %7s %9s %9s %9s %6s %6s %6s %5s %9s\n", "phase", "fps", "kbps",
                "draw ms", "enc ms", "cpu %", "ram MB", "peak MB", "rss MB", "drops", "cam", "ticks", "tier",
                "detect");
    for (const PhaseResult& r : results) {
        std::printf("%-28s %7.1f %8.0f %8.2f %8.2f %7.1f %9.1f %9.1f %9.1f %6llu %6llu %6llu %5d %4llu/%.0fms\n",
                    r.name.c_str(), r.fps, r.kbps, r.compose_ms, r.encode_ms, r.cpu_percent, r.memory.footprint_mb,
                    r.memory_peak, r.memory.resident_mb, static_cast<unsigned long long>(r.drops),
                    static_cast<unsigned long long>(r.camera_frames), static_cast<unsigned long long>(r.tick_frames),
                    r.cost_tier, static_cast<unsigned long long>(r.detections), r.detect_ms);
    }
    std::printf("after the stream ended: ram %.1f MB, rss %.1f MB\n", after.footprint_mb, after.resident_mb);
    return 0;
}

#else
int main() {
    return 0;
}
#endif
