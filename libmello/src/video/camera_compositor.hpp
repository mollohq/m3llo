#pragma once
// Draws the camera into an NV12 picture on the GPU (Windows, D3D11).
//
// The stream host's converter owns one. After the game picture is converted
// to NV12, the compositor draws the camera square onto its two planes: the
// Y plane through an R8 render target view, the CbCr plane through an R8G8
// one. The pixel shader samples the camera frame (uploaded as an R8 and an
// R8G8 texture with mips), converts its colours to the stream's BT.709
// studio range, and cuts the four corners with a soft edge.
//
// A GPU or driver that has no render target views on NV12 planes cannot run
// it. `initialize` then fails and the stream goes on without the camera.
//
// Threads: every call on the thread that holds the converter (the capture
// thread, or the encode thread for a still game picture, never both at
// once). The immediate context is multithread protected.

#ifdef _WIN32

#include "camera_layout.hpp"
#include "camera_source.hpp"

#include <d3d11.h>
#include <d3d11_4.h>
#include <wrl/client.h>

#include <array>
#include <memory>

namespace mello::video {

class CameraCompositor {
public:
    CameraCompositor() = default;
    ~CameraCompositor() = default;

    /// False when the device cannot draw onto NV12 planes, or a shader or a
    /// state fails. The compositor then draws nothing.
    bool initialize(ID3D11Device* device, ID3D11DeviceContext* context);

    /// Draws `frame`, cropped to `crop`, into the square `dst` of the NV12
    /// texture `target`. False when nothing was drawn.
    bool draw(ID3D11Texture2D* target, const CameraFrame& frame, const CameraCrop& crop,
              const PixelRect& dst);

    void shutdown();

private:
    struct TargetViews {
        ID3D11Texture2D* texture = nullptr;  // not owned: the key
        Microsoft::WRL::ComPtr<ID3D11RenderTargetView> y;
        Microsoft::WRL::ComPtr<ID3D11RenderTargetView> uv;
    };
    TargetViews* views_for(ID3D11Texture2D* target);
    bool upload(const CameraFrame& frame);

    Microsoft::WRL::ComPtr<ID3D11Device> device_;
    Microsoft::WRL::ComPtr<ID3D11DeviceContext> context_;
    Microsoft::WRL::ComPtr<ID3D11Multithread> multithread_;
    Microsoft::WRL::ComPtr<ID3D11VertexShader> vs_;
    Microsoft::WRL::ComPtr<ID3D11PixelShader> ps_;
    Microsoft::WRL::ComPtr<ID3D11Buffer> constants_;
    Microsoft::WRL::ComPtr<ID3D11BlendState> blend_;
    Microsoft::WRL::ComPtr<ID3D11RasterizerState> raster_;
    Microsoft::WRL::ComPtr<ID3D11SamplerState> sampler_;

    // The camera frame on the GPU: Y and CbCr, each with mips, so a large
    // camera picture scales down into a small square without shimmer.
    Microsoft::WRL::ComPtr<ID3D11Texture2D> cam_y_;
    Microsoft::WRL::ComPtr<ID3D11Texture2D> cam_uv_;
    Microsoft::WRL::ComPtr<ID3D11ShaderResourceView> cam_y_srv_;
    Microsoft::WRL::ComPtr<ID3D11ShaderResourceView> cam_uv_srv_;
    uint32_t cam_w_ = 0;
    uint32_t cam_h_ = 0;
    uint64_t cam_serial_ = 0;
    uint64_t cam_capture_us_ = 0;  // with the serial: which frame is uploaded

    // Views of the targets seen so far: the converter's ring slots.
    std::array<TargetViews, 4> views_{};
    size_t next_view_ = 0;
    bool ready_ = false;
};

}  // namespace mello::video

#endif
