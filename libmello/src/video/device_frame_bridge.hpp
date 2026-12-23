#pragma once
#ifdef _WIN32
#include <d3d11.h>
#include <dxgi.h>
#include <wrl/client.h>

namespace mello::video {

/// Carries a picture from one D3D11 device to another on the same adapter.
///
/// Desktop duplication waits for the next desktop image inside
/// `AcquireNextFrame`, and that call holds the lock of the device it runs on
/// for the whole wait. On the pipeline's device the encoder then waits for the
/// capture (12-STREAMING.md 3.1). So the duplication runs on a device of its
/// own, and this bridge hands each picture to the pipeline's device: one GPU
/// copy into a shared texture, with a keyed mutex for the order of the copy
/// and the read.
///
/// Thread: `publish` and `release` belong to one thread, the capture thread.
/// `initialize` runs before that thread starts.
class DeviceFrameBridge {
public:
    /// Makes the source device, on the adapter of `consumer_device`.
    bool initialize(ID3D11Device* consumer_device);

    /// The device the pictures come from. Nothing else may use it.
    ID3D11Device* source_device() const { return source_device_.Get(); }

    /// Copies `picture` (a texture of the source device) and returns the same
    /// picture as a texture of the consumer device. The caller owns it until
    /// `release()`, and only between the two may the consumer device read it.
    /// Null on failure; then there is nothing to release.
    ID3D11Texture2D* publish(ID3D11Texture2D* picture);

    /// Ends the read that `publish` started.
    void release();

    /// The longest wait for the shared texture. Only the capture thread takes
    /// it, so a wait means a fault, and a fault must not stop the thread.
    static constexpr DWORD kSyncWaitMs = 200;

private:
    bool ensure_texture(const D3D11_TEXTURE2D_DESC& picture);

    Microsoft::WRL::ComPtr<ID3D11Device>        consumer_device_;
    Microsoft::WRL::ComPtr<ID3D11Device>        source_device_;
    Microsoft::WRL::ComPtr<ID3D11DeviceContext> source_context_;

    // One texture, seen from both devices.
    Microsoft::WRL::ComPtr<ID3D11Texture2D> source_view_;
    Microsoft::WRL::ComPtr<IDXGIKeyedMutex> source_sync_;
    Microsoft::WRL::ComPtr<ID3D11Texture2D> consumer_view_;
    Microsoft::WRL::ComPtr<IDXGIKeyedMutex> consumer_sync_;
    UINT        width_ = 0;
    UINT        height_ = 0;
    DXGI_FORMAT format_ = DXGI_FORMAT_UNKNOWN;
    bool        consumer_holds_ = false;
};

} // namespace mello::video
#endif
