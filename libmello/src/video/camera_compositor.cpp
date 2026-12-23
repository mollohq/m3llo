#ifdef _WIN32
#include "camera_compositor.hpp"

#include "../util/log.hpp"

#include <cstring>
#include <d3d11_4.h>  // ID3D11Multithread
#include <d3dcommon.h>

using Microsoft::WRL::ComPtr;

namespace mello::video {

namespace {

constexpr const char* TAG = "video/camera";

// One quad from SV_VertexID. `plane` picks what the pixel shader writes:
// 0 is Y into an R8 view, 1 is Cb and Cr into an R8G8 view. The alpha is the
// octagon mask of camera_layout.cpp (camera_mask_alpha), and the blend state
// mixes the camera over the game picture with it.
constexpr const char* kShader = R"(
cbuffer Params : register(b0) {
    float4 dst_rect;   // clip space: left, top, right, bottom
    float4 src_rect;   // camera texture: u0, v0, u1, v1
    float4 params;     // x: corner cut, y: soft edge, z: plane
    float4 m0;         // camera YCbCr to stream YCbCr, row 0 and its offset
    float4 m1;
    float4 m2;
};
struct VsOut {
    float4 pos : SV_Position;
    float2 uv : TEXCOORD0;
    float2 q : TEXCOORD1;
};
VsOut VSMain(uint id : SV_VertexID) {
    float2 t = float2(id & 1, id >> 1);
    VsOut o;
    o.pos = float4(lerp(dst_rect.x, dst_rect.z, t.x), lerp(dst_rect.y, dst_rect.w, t.y), 0.0, 1.0);
    o.uv = float2(lerp(src_rect.x, src_rect.z, t.x), lerp(src_rect.y, src_rect.w, t.y));
    o.q = t;
    return o;
}
Texture2D cam_y : register(t0);
Texture2D cam_uv : register(t1);
SamplerState linear_sampler : register(s0);
float4 PSMain(VsOut i) : SV_Target {
    float3 yuv = float3(cam_y.Sample(linear_sampler, i.uv).r, cam_uv.Sample(linear_sampler, i.uv).rg);
    float3 o = float3(dot(m0.xyz, yuv) + m0.w, dot(m1.xyz, yuv) + m1.w, dot(m2.xyz, yuv) + m2.w);
    float2 p = abs(i.q - 0.5);
    float d = (1.0 - params.x - (p.x + p.y)) * 0.70710678;
    float a = saturate(d / params.y + 0.5);
    if (params.z < 0.5) return float4(o.x, 0.0, 0.0, a);
    return float4(o.y, o.z, 0.0, a);
}
)";

struct Constants {
    float dst_rect[4];
    float src_rect[4];
    float params[4];
    float matrix[12];
};

using D3DCompileFn = HRESULT(WINAPI*)(const void*, SIZE_T, const char*, const void*, void*,
                                      const char*, const char*, UINT, UINT, ID3DBlob**,
                                      ID3DBlob**);

}  // namespace

bool CameraCompositor::initialize(ID3D11Device* device, ID3D11DeviceContext* context) {
    shutdown();
    if (!device || !context) return false;
    device_ = device;
    context_ = context;
    // For the draw: a run of calls that no other thread may cut in on.
    context_.As(&multithread_);

    // The draw needs render target views on the planes of an NV12 texture.
    UINT nv12 = 0, r8 = 0, r8g8 = 0;
    if (FAILED(device_->CheckFormatSupport(DXGI_FORMAT_NV12, &nv12)) ||
        !(nv12 & D3D11_FORMAT_SUPPORT_RENDER_TARGET) ||
        FAILED(device_->CheckFormatSupport(DXGI_FORMAT_R8_UNORM, &r8)) ||
        !(r8 & D3D11_FORMAT_SUPPORT_RENDER_TARGET) ||
        FAILED(device_->CheckFormatSupport(DXGI_FORMAT_R8G8_UNORM, &r8g8)) ||
        !(r8g8 & D3D11_FORMAT_SUPPORT_RENDER_TARGET)) {
        MELLO_LOG_WARN(TAG, "this GPU cannot draw onto an NV12 picture; the camera is not drawn");
        return false;
    }

    // Loaded at run time, as the pointer draw does (video_preprocessor.cpp).
    HMODULE dll = LoadLibraryA("d3dcompiler_47.dll");
    if (!dll) {
        MELLO_LOG_WARN(TAG, "d3dcompiler_47.dll not found; the camera is not drawn");
        return false;
    }
    auto compile = reinterpret_cast<D3DCompileFn>(GetProcAddress(dll, "D3DCompile"));
    ComPtr<ID3DBlob> vs_blob, ps_blob, errors;
    bool ok = compile &&
              SUCCEEDED(compile(kShader, strlen(kShader), "camera.hlsl", nullptr, nullptr,
                                "VSMain", "vs_4_0", 0, 0, &vs_blob, &errors)) &&
              SUCCEEDED(compile(kShader, strlen(kShader), "camera.hlsl", nullptr, nullptr,
                                "PSMain", "ps_4_0", 0, 0, &ps_blob, &errors));
    if (!ok && errors) {
        MELLO_LOG_ERROR(TAG, "camera shader: %s", static_cast<const char*>(errors->GetBufferPointer()));
    }
    if (ok) {
        ok = SUCCEEDED(device_->CreateVertexShader(vs_blob->GetBufferPointer(),
                                                   vs_blob->GetBufferSize(), nullptr, &vs_)) &&
             SUCCEEDED(device_->CreatePixelShader(ps_blob->GetBufferPointer(),
                                                  ps_blob->GetBufferSize(), nullptr, &ps_));
    }
    // The blobs' code lives in the compiler DLL: release them before it goes.
    vs_blob.Reset();
    ps_blob.Reset();
    errors.Reset();
    FreeLibrary(dll);
    if (!ok) {
        shutdown();
        return false;
    }

    D3D11_BUFFER_DESC cb{};
    cb.ByteWidth = sizeof(Constants);
    cb.Usage = D3D11_USAGE_DEFAULT;
    cb.BindFlags = D3D11_BIND_CONSTANT_BUFFER;
    D3D11_BLEND_DESC blend{};
    blend.RenderTarget[0].BlendEnable = TRUE;
    blend.RenderTarget[0].SrcBlend = D3D11_BLEND_SRC_ALPHA;
    blend.RenderTarget[0].DestBlend = D3D11_BLEND_INV_SRC_ALPHA;
    blend.RenderTarget[0].BlendOp = D3D11_BLEND_OP_ADD;
    blend.RenderTarget[0].SrcBlendAlpha = D3D11_BLEND_ONE;
    blend.RenderTarget[0].DestBlendAlpha = D3D11_BLEND_ZERO;
    blend.RenderTarget[0].BlendOpAlpha = D3D11_BLEND_OP_ADD;
    blend.RenderTarget[0].RenderTargetWriteMask = D3D11_COLOR_WRITE_ENABLE_ALL;
    D3D11_RASTERIZER_DESC raster{};
    raster.FillMode = D3D11_FILL_SOLID;
    raster.CullMode = D3D11_CULL_NONE;
    raster.DepthClipEnable = TRUE;
    D3D11_SAMPLER_DESC sampler{};
    sampler.Filter = D3D11_FILTER_MIN_MAG_MIP_LINEAR;
    sampler.AddressU = sampler.AddressV = sampler.AddressW = D3D11_TEXTURE_ADDRESS_CLAMP;
    sampler.MaxLOD = D3D11_FLOAT32_MAX;
    if (FAILED(device_->CreateBuffer(&cb, nullptr, &constants_)) ||
        FAILED(device_->CreateBlendState(&blend, &blend_)) ||
        FAILED(device_->CreateRasterizerState(&raster, &raster_)) ||
        FAILED(device_->CreateSamplerState(&sampler, &sampler_))) {
        MELLO_LOG_ERROR(TAG, "camera draw states failed; the camera is not drawn");
        shutdown();
        return false;
    }
    ready_ = true;
    return true;
}

void CameraCompositor::shutdown() {
    ready_ = false;
    for (auto& v : views_) v = TargetViews{};
    next_view_ = 0;
    cam_y_srv_.Reset();
    cam_uv_srv_.Reset();
    cam_y_.Reset();
    cam_uv_.Reset();
    cam_w_ = cam_h_ = 0;
    cam_serial_ = 0;
    cam_capture_us_ = 0;
    multithread_.Reset();
    sampler_.Reset();
    raster_.Reset();
    blend_.Reset();
    constants_.Reset();
    ps_.Reset();
    vs_.Reset();
    context_.Reset();
    device_.Reset();
}

CameraCompositor::TargetViews* CameraCompositor::views_for(ID3D11Texture2D* target) {
    for (auto& v : views_) {
        if (v.texture == target) return &v;
    }
    TargetViews made{};
    D3D11_RENDER_TARGET_VIEW_DESC desc{};
    desc.ViewDimension = D3D11_RTV_DIMENSION_TEXTURE2D;
    desc.Format = DXGI_FORMAT_R8_UNORM;
    if (FAILED(device_->CreateRenderTargetView(target, &desc, &made.y))) return nullptr;
    desc.Format = DXGI_FORMAT_R8G8_UNORM;
    if (FAILED(device_->CreateRenderTargetView(target, &desc, &made.uv))) return nullptr;
    made.texture = target;
    // The ring has three slots; a fourth entry is room for the kept picture.
    // An older entry is replaced: its views hold a reference to a texture
    // the converter still owns, so nothing dangles.
    TargetViews& slot = views_[next_view_];
    next_view_ = (next_view_ + 1) % views_.size();
    slot = std::move(made);
    return &slot;
}

bool CameraCompositor::upload(const CameraFrame& frame) {
    if (frame.width < 2 || frame.height < 2 ||
        frame.nv12.size() != static_cast<size_t>(frame.width) * frame.height * 3 / 2) {
        return false;
    }
    if (!cam_y_ || cam_w_ != frame.width || cam_h_ != frame.height) {
        cam_y_srv_.Reset();
        cam_uv_srv_.Reset();
        cam_y_.Reset();
        cam_uv_.Reset();
        D3D11_TEXTURE2D_DESC td{};
        td.Width = frame.width;
        td.Height = frame.height;
        td.MipLevels = 0;  // the whole chain
        td.ArraySize = 1;
        td.Format = DXGI_FORMAT_R8_UNORM;
        td.SampleDesc.Count = 1;
        td.Usage = D3D11_USAGE_DEFAULT;
        td.BindFlags = D3D11_BIND_SHADER_RESOURCE | D3D11_BIND_RENDER_TARGET;
        td.MiscFlags = D3D11_RESOURCE_MISC_GENERATE_MIPS;
        if (FAILED(device_->CreateTexture2D(&td, nullptr, &cam_y_)) ||
            FAILED(device_->CreateShaderResourceView(cam_y_.Get(), nullptr, &cam_y_srv_))) {
            cam_y_.Reset();
            return false;
        }
        td.Width = frame.width / 2;
        td.Height = frame.height / 2;
        td.Format = DXGI_FORMAT_R8G8_UNORM;
        if (FAILED(device_->CreateTexture2D(&td, nullptr, &cam_uv_)) ||
            FAILED(device_->CreateShaderResourceView(cam_uv_.Get(), nullptr, &cam_uv_srv_))) {
            cam_y_.Reset();
            cam_uv_.Reset();
            cam_y_srv_.Reset();
            return false;
        }
        cam_w_ = frame.width;
        cam_h_ = frame.height;
        cam_serial_ = 0;
        cam_capture_us_ = 0;
    }
    if (cam_serial_ == frame.serial && cam_capture_us_ == frame.capture_us) return true;

    const uint8_t* y = frame.nv12.data();
    const uint8_t* uv = y + static_cast<size_t>(frame.width) * frame.height;
    context_->UpdateSubresource(cam_y_.Get(), 0, nullptr, y, frame.width, 0);
    context_->UpdateSubresource(cam_uv_.Get(), 0, nullptr, uv, frame.width, 0);
    context_->GenerateMips(cam_y_srv_.Get());
    context_->GenerateMips(cam_uv_srv_.Get());
    cam_serial_ = frame.serial;
    cam_capture_us_ = frame.capture_us;
    return true;
}

bool CameraCompositor::draw(ID3D11Texture2D* target, const CameraFrame& frame,
                            const CameraCrop& crop, const PixelRect& dst) {
    if (!ready_ || !target || dst.width == 0 || dst.height == 0) return false;
    D3D11_TEXTURE2D_DESC td{};
    target->GetDesc(&td);
    if (td.Format != DXGI_FORMAT_NV12 || dst.x + dst.width > td.Width ||
        dst.y + dst.height > td.Height) {
        return false;
    }
    // The draw sets pipeline state over several calls. The context is
    // shared with the capture threads and with a second converter (the game
    // clip replay), and each call alone is protected, a run of calls is not:
    // hold the device's own lock for the whole draw.
    struct ContextLock {
        ID3D11Multithread* m;
        explicit ContextLock(ID3D11Multithread* mt) : m(mt) {
            if (m) m->Enter();
        }
        ~ContextLock() {
            if (m) m->Leave();
        }
    } lock(multithread_.Get());

    TargetViews* views = views_for(target);
    if (!views) return false;
    if (!upload(frame)) return false;

    const float w = static_cast<float>(td.Width);
    const float h = static_cast<float>(td.Height);
    const CropUv uv = camera_crop_uv(crop, frame.aspect());
    Constants c{};
    c.dst_rect[0] = 2.0f * dst.x / w - 1.0f;
    c.dst_rect[1] = 1.0f - 2.0f * dst.y / h;
    c.dst_rect[2] = 2.0f * (dst.x + dst.width) / w - 1.0f;
    c.dst_rect[3] = 1.0f - 2.0f * (dst.y + dst.height) / h;
    c.src_rect[0] = uv.u0;
    c.src_rect[1] = uv.v0;
    c.src_rect[2] = uv.u1;
    c.src_rect[3] = uv.v1;
    c.params[0] = kCameraCornerCut;
    c.params[1] = 1.5f / static_cast<float>(dst.width);
    camera_colour_matrix(frame.matrix, frame.full_range, c.matrix);

    ID3D11ShaderResourceView* srvs[2] = {cam_y_srv_.Get(), cam_uv_srv_.Get()};
    ID3D11SamplerState* sampler = sampler_.Get();
    ID3D11Buffer* cb = constants_.Get();
    const float blend_factor[4] = {0, 0, 0, 0};
    context_->IASetInputLayout(nullptr);
    context_->IASetPrimitiveTopology(D3D11_PRIMITIVE_TOPOLOGY_TRIANGLESTRIP);
    context_->VSSetShader(vs_.Get(), nullptr, 0);
    context_->VSSetConstantBuffers(0, 1, &cb);
    context_->PSSetShader(ps_.Get(), nullptr, 0);
    context_->PSSetConstantBuffers(0, 1, &cb);
    context_->PSSetShaderResources(0, 2, srvs);
    context_->PSSetSamplers(0, 1, &sampler);
    context_->RSSetState(raster_.Get());
    context_->OMSetBlendState(blend_.Get(), blend_factor, 0xFFFFFFFF);

    // Y, at the picture size.
    c.params[2] = 0.0f;
    context_->UpdateSubresource(constants_.Get(), 0, nullptr, &c, 0, 0);
    D3D11_VIEWPORT viewport{0.0f, 0.0f, w, h, 0.0f, 1.0f};
    context_->RSSetViewports(1, &viewport);
    ID3D11RenderTargetView* rtv = views->y.Get();
    context_->OMSetRenderTargets(1, &rtv, nullptr);
    context_->Draw(4, 0);

    // Cb and Cr, at half the size.
    c.params[2] = 1.0f;
    context_->UpdateSubresource(constants_.Get(), 0, nullptr, &c, 0, 0);
    viewport.Width = w / 2.0f;
    viewport.Height = h / 2.0f;
    context_->RSSetViewports(1, &viewport);
    rtv = views->uv.Get();
    context_->OMSetRenderTargets(1, &rtv, nullptr);
    context_->Draw(4, 0);

    // Unbind, so the picture can be the encoder's input.
    ID3D11RenderTargetView* no_rtv = nullptr;
    ID3D11ShaderResourceView* no_srvs[2] = {nullptr, nullptr};
    context_->OMSetRenderTargets(1, &no_rtv, nullptr);
    context_->PSSetShaderResources(0, 2, no_srvs);
    return true;
}

}  // namespace mello::video
#endif
