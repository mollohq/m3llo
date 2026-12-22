#ifdef _WIN32
#include "device_frame_bridge.hpp"
#include "../util/log.hpp"

using Microsoft::WRL::ComPtr;

namespace mello::video {

static constexpr const char* TAG = "video/bridge";

bool DeviceFrameBridge::initialize(ID3D11Device* consumer_device) {
    if (!consumer_device) return false;
    consumer_device_ = consumer_device;

    // A shared texture opens only on a device of the same adapter.
    ComPtr<IDXGIDevice> dxgi_device;
    ComPtr<IDXGIAdapter> adapter;
    HRESULT hr = consumer_device->QueryInterface(IID_PPV_ARGS(&dxgi_device));
    if (SUCCEEDED(hr)) hr = dxgi_device->GetAdapter(&adapter);
    if (FAILED(hr)) {
        MELLO_LOG_ERROR(TAG, "no adapter of the consumer device: hr=0x%08X", hr);
        return false;
    }

    const D3D_FEATURE_LEVEL levels[] = {D3D_FEATURE_LEVEL_11_1, D3D_FEATURE_LEVEL_11_0};
    hr = D3D11CreateDevice(adapter.Get(), D3D_DRIVER_TYPE_UNKNOWN, nullptr,
                           D3D11_CREATE_DEVICE_BGRA_SUPPORT, levels, _countof(levels),
                           D3D11_SDK_VERSION, &source_device_, nullptr, &source_context_);
    if (FAILED(hr)) {
        MELLO_LOG_ERROR(TAG, "D3D11CreateDevice for the source failed: hr=0x%08X", hr);
        return false;
    }
    return true;
}

bool DeviceFrameBridge::ensure_texture(const D3D11_TEXTURE2D_DESC& picture) {
    if (source_view_ && picture.Width == width_ && picture.Height == height_ &&
        picture.Format == format_) {
        return true;
    }
    source_view_.Reset();
    source_sync_.Reset();
    consumer_view_.Reset();
    consumer_sync_.Reset();
    width_ = height_ = 0;
    format_ = DXGI_FORMAT_UNKNOWN;

    D3D11_TEXTURE2D_DESC desc{};
    desc.Width = picture.Width;
    desc.Height = picture.Height;
    desc.MipLevels = 1;
    desc.ArraySize = 1;
    desc.Format = picture.Format;
    desc.SampleDesc.Count = 1;
    desc.Usage = D3D11_USAGE_DEFAULT;
    // What a capture backend hands over: the preprocessor makes a video
    // processor input view of it.
    desc.BindFlags = D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE;
    desc.MiscFlags = D3D11_RESOURCE_MISC_SHARED_KEYEDMUTEX;

    ComPtr<ID3D11Texture2D> source_view;
    ComPtr<IDXGIKeyedMutex> source_sync;
    ComPtr<IDXGIResource> resource;
    HANDLE handle = nullptr;
    HRESULT hr = source_device_->CreateTexture2D(&desc, nullptr, &source_view);
    if (SUCCEEDED(hr)) hr = source_view.As(&source_sync);
    if (SUCCEEDED(hr)) hr = source_view.As(&resource);
    if (SUCCEEDED(hr)) hr = resource->GetSharedHandle(&handle);
    if (FAILED(hr) || !handle) {
        MELLO_LOG_ERROR(TAG, "shared texture %ux%u fmt=%u failed: hr=0x%08X", desc.Width,
                        desc.Height, desc.Format, hr);
        return false;
    }

    ComPtr<ID3D11Texture2D> consumer_view;
    ComPtr<IDXGIKeyedMutex> consumer_sync;
    hr = consumer_device_->OpenSharedResource(handle, IID_PPV_ARGS(&consumer_view));
    if (SUCCEEDED(hr)) hr = consumer_view.As(&consumer_sync);
    if (FAILED(hr)) {
        MELLO_LOG_ERROR(TAG, "the consumer device cannot open the shared texture: hr=0x%08X", hr);
        return false;
    }

    source_view_ = std::move(source_view);
    source_sync_ = std::move(source_sync);
    consumer_view_ = std::move(consumer_view);
    consumer_sync_ = std::move(consumer_sync);
    width_ = desc.Width;
    height_ = desc.Height;
    format_ = desc.Format;
    MELLO_LOG_INFO(TAG, "shared texture %ux%u fmt=%u", width_, height_, format_);
    return true;
}

ID3D11Texture2D* DeviceFrameBridge::publish(ID3D11Texture2D* picture) {
    if (!picture || !source_device_ || consumer_holds_) return nullptr;
    D3D11_TEXTURE2D_DESC desc{};
    picture->GetDesc(&desc);
    if (!ensure_texture(desc)) return nullptr;

    // AcquireSync reports a timeout with a success code, so compare with S_OK.
    HRESULT hr = source_sync_->AcquireSync(0, kSyncWaitMs);
    if (hr != S_OK) {
        MELLO_LOG_WARN(TAG, "source AcquireSync: hr=0x%08X", hr);
        return nullptr;
    }
    source_context_->CopyResource(source_view_.Get(), picture);
    // The release puts the copy in front of every later read on the other
    // device. That order is what the keyed mutex is for.
    source_sync_->ReleaseSync(0);

    hr = consumer_sync_->AcquireSync(0, kSyncWaitMs);
    if (hr != S_OK) {
        MELLO_LOG_WARN(TAG, "consumer AcquireSync: hr=0x%08X", hr);
        return nullptr;
    }
    consumer_holds_ = true;
    return consumer_view_.Get();
}

void DeviceFrameBridge::release() {
    if (!consumer_holds_) return;
    consumer_holds_ = false;
    consumer_sync_->ReleaseSync(0);
}

} // namespace mello::video
#endif
