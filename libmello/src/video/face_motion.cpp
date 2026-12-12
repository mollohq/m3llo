#include "face_motion.hpp"

#include <algorithm>
#include <cmath>

namespace mello::video {

FaceMotion::FaceMotion(float aspect, FaceMotionConfig config) : config_(config) {
    set_aspect(aspect);
    reset();
}

void FaceMotion::set_aspect(float aspect) {
    aspect_ = aspect > 0.0f ? aspect : 16.0f / 9.0f;
    current_ = clamp_camera_crop(current_, aspect_);
    target_ = clamp_camera_crop(target_, aspect_);
}

void FaceMotion::reset() {
    current_ = clamp_camera_crop(CameraCrop{}, aspect_);
    target_ = current_;
    face_seen_ = false;
    following_ = false;
    seen_since_us_ = 0;
    last_seen_us_ = 0;
    last_advance_us_ = 0;
}

CameraCrop FaceMotion::crop_for(const FaceBox& face) const {
    CameraCrop crop{};
    crop.cx = face.x + face.width * 0.5f;
    crop.cy = face.y + face.height * (0.5f + config_.centre_drop);
    crop.side = std::max(config_.min_side, face.height * config_.side_per_face);
    return clamp_camera_crop(crop, aspect_);
}

bool FaceMotion::outside_dead_zone(const CameraCrop& next, float face_height) const {
    // Distances in camera heights, so the two axes compare.
    const float dx = (next.cx - target_.cx) * aspect_;
    const float dy = next.cy - target_.cy;
    const float limit = config_.dead_zone * face_height;
    if (std::fabs(dx) > limit || std::fabs(dy) > limit) return true;
    if (target_.side <= 0.0f) return true;
    return std::fabs(next.side / target_.side - 1.0f) > config_.size_dead_zone;
}

void FaceMotion::on_detection(const FaceBox* faces, size_t count, uint64_t now_us) {
    const FaceBox* largest = nullptr;
    for (size_t i = 0; faces && i < count; ++i) {
        const FaceBox& f = faces[i];
        if (!(f.width > 0.0f) || !(f.height > 0.0f)) continue;
        if (!largest || f.width * f.height > largest->width * largest->height) largest = &f;
    }

    if (!largest) {
        // No face. The crop stays for the hold, then goes home.
        face_seen_ = false;
        if (following_ && now_us - last_seen_us_ >= config_.lost_face_hold_us) {
            following_ = false;
            target_ = clamp_camera_crop(CameraCrop{}, aspect_);
        }
        return;
    }

    if (!face_seen_) {
        face_seen_ = true;
        seen_since_us_ = now_us;
    }
    last_seen_us_ = now_us;

    const bool was_following = following_;
    if (!following_) {
        if (now_us - seen_since_us_ < config_.new_face_hold_us) return;
        following_ = true;
    }

    const CameraCrop next = crop_for(*largest);
    // The first target of a face is always taken. After that, only a move
    // out of the dead zone.
    if (!was_following || outside_dead_zone(next, largest->height)) target_ = next;
}

CameraCrop FaceMotion::advance(uint64_t now_us) {
    // The face went away between two detections that both saw nothing new:
    // the hold also ends here, so a detector that stops does not freeze the
    // crop on an empty chair.
    if (following_ && !face_seen_ && now_us > last_seen_us_ &&
        now_us - last_seen_us_ >= config_.lost_face_hold_us) {
        following_ = false;
        target_ = clamp_camera_crop(CameraCrop{}, aspect_);
    }

    if (last_advance_us_ == 0 || now_us <= last_advance_us_) {
        last_advance_us_ = now_us;
        return current_;
    }
    const double dt = static_cast<double>(now_us - last_advance_us_) / 1'000'000.0;
    last_advance_us_ = now_us;

    const double tau = config_.glide_seconds > 0.0f ? config_.glide_seconds : 0.001;
    const float k = static_cast<float>(1.0 - std::exp(-dt / tau));
    current_.cx += (target_.cx - current_.cx) * k;
    current_.cy += (target_.cy - current_.cy) * k;
    current_.side += (target_.side - current_.side) * k;
    current_ = clamp_camera_crop(current_, aspect_);
    return current_;
}

}  // namespace mello::video
