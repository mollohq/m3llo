// The bridge between the desktop duplication's own D3D11 device and the
// pipeline's device (device_frame_bridge.hpp, 12-STREAMING.md 3.1).
//
// The tests need two D3D11 devices on one adapter and no monitor, so they run
// in an SSH session too. They skip under CI like the other GPU tests here.

#include <gtest/gtest.h>

#ifdef _WIN32

#include <windows.h>

#include <d3d11.h>
#include <d3d11_4.h>
#include <wrl/client.h>

#include <atomic>
#include <chrono>
#include <cstdint>
#include <cstdlib>
#include <cstring>
#include <string>
#include <thread>
#include <vector>

#include "video/device_frame_bridge.hpp"
#include "video/graphics_device.hpp"

using namespace mello::video;
using Microsoft::WRL::ComPtr;

namespace {

bool running_under_ci() {
    const char* ci = std::getenv("CI");
    return ci && *ci && std::string(ci) != "0" && std::string(ci) != "false";
}

class DeviceFrameBridgeTest : public ::testing::Test {
protected:
    void SetUp() override {
        if (running_under_ci()) GTEST_SKIP() << "GPU test skipped under CI";
        device_ = create_d3d11_device();
        if (!device_.handle) GTEST_SKIP() << "No D3D11 device available";
        consumer_.Attach(device_.d3d11());
        consumer_->GetImmediateContext(&consumer_context_);
    }

    // A BGRA picture of one colour on `device`.
    static ComPtr<ID3D11Texture2D> picture(ID3D11Device* device, uint32_t w, uint32_t h, uint8_t b,
                                           uint8_t g, uint8_t r) {
        std::vector<uint8_t> px(static_cast<size_t>(w) * h * 4);
        for (size_t i = 0; i < px.size(); i += 4) {
            px[i] = b;
            px[i + 1] = g;
            px[i + 2] = r;
            px[i + 3] = 255;
        }
        D3D11_TEXTURE2D_DESC desc{};
        desc.Width = w;
        desc.Height = h;
        desc.MipLevels = 1;
        desc.ArraySize = 1;
        desc.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
        desc.SampleDesc.Count = 1;
        desc.Usage = D3D11_USAGE_DEFAULT;
        desc.BindFlags = D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE;
        D3D11_SUBRESOURCE_DATA data{};
        data.pSysMem = px.data();
        data.SysMemPitch = w * 4;
        ComPtr<ID3D11Texture2D> texture;
        if (FAILED(device->CreateTexture2D(&desc, &data, &texture))) return nullptr;
        return texture;
    }

    // The first pixel of `texture`, read on the consumer device.
    uint32_t first_pixel(ID3D11Texture2D* texture) {
        D3D11_TEXTURE2D_DESC desc{};
        texture->GetDesc(&desc);
        desc.Usage = D3D11_USAGE_STAGING;
        desc.BindFlags = 0;
        desc.MiscFlags = 0;
        desc.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
        ComPtr<ID3D11Texture2D> staging;
        if (FAILED(consumer_->CreateTexture2D(&desc, nullptr, &staging))) return 0xDEADBEEF;
        consumer_context_->CopyResource(staging.Get(), texture);
        D3D11_MAPPED_SUBRESOURCE map{};
        if (FAILED(consumer_context_->Map(staging.Get(), 0, D3D11_MAP_READ, 0, &map))) return 0xDEADBEEF;
        uint32_t px = 0;
        std::memcpy(&px, map.pData, 4);
        consumer_context_->Unmap(staging.Get(), 0);
        return px;
    }

    GraphicsDevice device_{};
    ComPtr<ID3D11Device> consumer_;
    ComPtr<ID3D11DeviceContext> consumer_context_;
};

TEST_F(DeviceFrameBridgeTest, SourceDeviceIsItsOwnDeviceOnTheSameAdapter) {
    DeviceFrameBridge bridge;
    ASSERT_TRUE(bridge.initialize(consumer_.Get()));
    ASSERT_NE(bridge.source_device(), nullptr);
    EXPECT_NE(bridge.source_device(), consumer_.Get());

    auto luid_of = [](ID3D11Device* device) {
        ComPtr<IDXGIDevice> dxgi;
        ComPtr<IDXGIAdapter> adapter;
        DXGI_ADAPTER_DESC desc{};
        EXPECT_TRUE(SUCCEEDED(device->QueryInterface(IID_PPV_ARGS(&dxgi))));
        EXPECT_TRUE(SUCCEEDED(dxgi->GetAdapter(&adapter)));
        adapter->GetDesc(&desc);
        return (static_cast<uint64_t>(static_cast<uint32_t>(desc.AdapterLuid.HighPart)) << 32) |
               desc.AdapterLuid.LowPart;
    };
    EXPECT_EQ(luid_of(bridge.source_device()), luid_of(consumer_.Get()));
}

// Every picture arrives on the consumer device, and it is the newest one: the
// copy on the source device is in front of the read on the consumer device.
TEST_F(DeviceFrameBridgeTest, EachPublishedPictureIsTheOneTheConsumerReads) {
    DeviceFrameBridge bridge;
    ASSERT_TRUE(bridge.initialize(consumer_.Get()));
    for (int i = 0; i < 120; ++i) {
        const uint8_t b = static_cast<uint8_t>(i), g = static_cast<uint8_t>(255 - i), r = 7;
        auto source = picture(bridge.source_device(), 640, 360, b, g, r);
        ASSERT_NE(source, nullptr);
        ID3D11Texture2D* delivered = bridge.publish(source.Get());
        ASSERT_NE(delivered, nullptr) << "picture " << i;

        ComPtr<ID3D11Device> owner;
        delivered->GetDevice(&owner);
        EXPECT_EQ(owner.Get(), consumer_.Get());

        const uint32_t want = 0xFF000000u | (static_cast<uint32_t>(r) << 16) |
                              (static_cast<uint32_t>(g) << 8) | b;
        EXPECT_EQ(first_pixel(delivered), want) << "picture " << i;
        bridge.release();
    }
}

TEST_F(DeviceFrameBridgeTest, ANewSizeGetsANewTexture) {
    DeviceFrameBridge bridge;
    ASSERT_TRUE(bridge.initialize(consumer_.Get()));
    auto small_picture = picture(bridge.source_device(), 320, 180, 10, 20, 30);
    auto large_picture = picture(bridge.source_device(), 1280, 720, 40, 50, 60);
    ASSERT_NE(small_picture, nullptr);
    ASSERT_NE(large_picture, nullptr);

    ID3D11Texture2D* delivered = bridge.publish(small_picture.Get());
    ASSERT_NE(delivered, nullptr);
    D3D11_TEXTURE2D_DESC desc{};
    delivered->GetDesc(&desc);
    EXPECT_EQ(desc.Width, 320u);
    EXPECT_EQ(desc.Height, 180u);
    bridge.release();

    delivered = bridge.publish(large_picture.Get());
    ASSERT_NE(delivered, nullptr);
    delivered->GetDesc(&desc);
    EXPECT_EQ(desc.Width, 1280u);
    EXPECT_EQ(desc.Height, 720u);
    EXPECT_EQ(first_pixel(delivered), 0xFF000000u | (60u << 16) | (50u << 8) | 40u);
    bridge.release();
}

// A second publish before the release would hand out a texture that the
// consumer still reads.
TEST_F(DeviceFrameBridgeTest, PublishIsRefusedUntilTheRelease) {
    DeviceFrameBridge bridge;
    ASSERT_TRUE(bridge.initialize(consumer_.Get()));
    auto source = picture(bridge.source_device(), 320, 180, 1, 2, 3);
    ASSERT_NE(source, nullptr);
    ASSERT_NE(bridge.publish(source.Get()), nullptr);
    EXPECT_EQ(bridge.publish(source.Get()), nullptr);
    bridge.release();
    EXPECT_NE(bridge.publish(source.Get()), nullptr);
    bridge.release();
}

// The reason for the bridge: a thread that holds the lock of the source device
// does not hold the lock of the consumer device. Desktop duplication holds its
// device's lock for the whole wait for the next desktop image.
TEST_F(DeviceFrameBridgeTest, ALockedSourceDeviceLeavesTheConsumerDeviceFree) {
    DeviceFrameBridge bridge;
    ASSERT_TRUE(bridge.initialize(consumer_.Get()));
    ComPtr<ID3D11DeviceContext> source_context;
    bridge.source_device()->GetImmediateContext(&source_context);
    ComPtr<ID3D11Multithread> source_lock, consumer_lock;
    ASSERT_TRUE(SUCCEEDED(source_context.As(&source_lock)));
    ASSERT_TRUE(SUCCEEDED(consumer_context_.As(&consumer_lock)));
    source_lock->SetMultithreadProtected(TRUE);
    ASSERT_TRUE(consumer_lock->GetMultithreadProtected());

    std::atomic<bool> held{false}, done{false};
    std::thread holder([&] {
        source_lock->Enter();
        held = true;
        while (!done.load()) std::this_thread::sleep_for(std::chrono::milliseconds(1));
        source_lock->Leave();
    });
    while (!held.load()) std::this_thread::sleep_for(std::chrono::milliseconds(1));

    const auto t0 = std::chrono::steady_clock::now();
    consumer_lock->Enter();
    consumer_lock->Leave();
    const double ms =
        std::chrono::duration<double, std::milli>(std::chrono::steady_clock::now() - t0).count();
    done = true;
    holder.join();
    EXPECT_LT(ms, 50.0);
}

}  // namespace

#endif  // _WIN32
