#define _USE_MATH_DEFINES
#include <cmath>
#include <gtest/gtest.h>
#include "audio/clip_encoder.hpp"
#include <chrono>
#include <cstdint>
#include <cstring>
#include <filesystem>
#include <fstream>
#include <string>
#include <utility>
#include <vector>

// The voice clip encoder: WAV in, MP4/AAC out, and back to PCM.
// macOS runs the AudioToolbox file that the iOS lib also builds, so this test
// covers the iOS encoder on the Mac.

using namespace mello::audio;
namespace fs = std::filesystem;

namespace {

constexpr uint32_t kRate = 48000;

void put_u16(std::ofstream& f, uint16_t v) { f.write(reinterpret_cast<const char*>(&v), 2); }
void put_u32(std::ofstream& f, uint32_t v) { f.write(reinterpret_cast<const char*>(&v), 4); }

// A 16-bit mono PCM WAV, the format ClipBuffer::capture writes.
void write_wav(const fs::path& path, const std::vector<int16_t>& pcm) {
    std::ofstream f(path, std::ios::binary);
    const uint32_t data_bytes = static_cast<uint32_t>(pcm.size() * sizeof(int16_t));
    f.write("RIFF", 4);
    put_u32(f, 36 + data_bytes);
    f.write("WAVE", 4);
    f.write("fmt ", 4);
    put_u32(f, 16);
    put_u16(f, 1);             // PCM
    put_u16(f, 1);             // mono
    put_u32(f, kRate);
    put_u32(f, kRate * 2);     // byte rate
    put_u16(f, 2);             // block align
    put_u16(f, 16);            // bits per sample
    f.write("data", 4);
    put_u32(f, data_bytes);
    f.write(reinterpret_cast<const char*>(pcm.data()), data_bytes);
}

double rms(const int16_t* s, size_t n) {
    double sum = 0.0;
    for (size_t i = 0; i < n; ++i) sum += double(s[i]) * double(s[i]);
    return n ? std::sqrt(sum / double(n)) : 0.0;
}

// The type and size of each top-level box of an MP4 file.
std::vector<std::pair<std::string, uint64_t>> top_level_boxes(const fs::path& path) {
    std::vector<std::pair<std::string, uint64_t>> out;
    std::ifstream f(path, std::ios::binary);
    const uint64_t end = fs::file_size(path);
    uint64_t pos = 0;
    while (pos + 8 <= end) {
        unsigned char h[8];
        f.seekg(static_cast<std::streamoff>(pos));
        if (!f.read(reinterpret_cast<char*>(h), 8)) break;
        const uint64_t size = (uint64_t(h[0]) << 24) | (uint64_t(h[1]) << 16) |
                              (uint64_t(h[2]) << 8) | uint64_t(h[3]);
        if (size < 8) break;  // 0 and 1 (to the end, 64-bit size) are not used here
        out.emplace_back(std::string(reinterpret_cast<char*>(h + 4), 4), size);
        pos += size;
    }
    return out;
}

class ClipEncoderTest : public ::testing::Test {
protected:
    void SetUp() override {
        const auto stamp = std::chrono::steady_clock::now().time_since_epoch().count();
        dir_ = fs::temp_directory_path() / ("mello_clip_encoder_test_" + std::to_string(stamp));
        fs::create_directories(dir_);
    }
    void TearDown() override {
        std::error_code ec;
        fs::remove_all(dir_, ec);
    }
    fs::path dir_;
};

} // namespace

#if defined(__APPLE__)

TEST_F(ClipEncoderTest, EncodesWavToMp4AndDecodesBack) {
    // Two seconds of a 440 Hz tone at about -12 dBFS.
    const size_t n = kRate * 2;
    std::vector<int16_t> pcm(n);
    for (size_t i = 0; i < n; ++i) {
        pcm[i] = static_cast<int16_t>(8000.0 * std::sin(2.0 * M_PI * 440.0 * double(i) / kRate));
    }
    const fs::path wav = dir_ / "clip.wav";
    const fs::path mp4 = dir_ / "clip.mp4";
    write_wav(wav, pcm);

    ASSERT_TRUE(encode_wav_to_mp4(wav.string(), mp4.string(), 64000));
    ASSERT_TRUE(fs::exists(mp4));

    // An MP4 file starts with its `ftyp` box. The audio is in `mdat`. The
    // file also holds a `free` box that the writer reserves, so the file
    // size does not show the bit rate.
    const auto boxes = top_level_boxes(mp4);
    ASSERT_FALSE(boxes.empty());
    EXPECT_EQ(boxes.front().first, "ftyp");
    uint64_t mdat = 0;
    for (const auto& b : boxes) {
        if (b.first == "mdat") mdat = b.second;
    }
    // 64 kbps for 2 s is 16 KB at most. Under it, the encoder keeps the
    // bit rate that the caller asks for.
    EXPECT_GT(mdat, 2000u);
    EXPECT_LE(mdat, 64000u / 8 * 2 + 1024);

    const auto decoded = decode_mp4_to_pcm(mp4.string());
    // The decoder trims the AAC priming, so the length is close to the input.
    ASSERT_GE(decoded.size(), n - kRate / 10);
    EXPECT_LE(decoded.size(), n + kRate / 10);

    // The tone survives: the level of the middle second is within 1 dB.
    const double in_rms = rms(pcm.data() + kRate / 2, kRate);
    const double out_rms = rms(decoded.data() + kRate / 2, kRate);
    EXPECT_NEAR(20.0 * std::log10(out_rms / in_rms), 0.0, 1.0);
}

TEST_F(ClipEncoderTest, MissingWavFails) {
    EXPECT_FALSE(encode_wav_to_mp4((dir_ / "none.wav").string(), (dir_ / "out.mp4").string(), 64000));
}

TEST_F(ClipEncoderTest, EmptyWavFails) {
    const fs::path wav = dir_ / "empty.wav";
    write_wav(wav, {});
    EXPECT_FALSE(encode_wav_to_mp4(wav.string(), (dir_ / "out.mp4").string(), 64000));
}

#endif // __APPLE__
