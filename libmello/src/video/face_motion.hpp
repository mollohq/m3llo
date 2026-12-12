#pragma once
// Head following: where the camera crop goes when the face moves.
//
// A face detector gives face boxes a few times per second. This class turns
// them into the crop of the camera picture for each frame. It has no OS
// part and no clock of its own: the caller gives the time with every call,
// so a test runs it on a made-up clock.
//
// The rules:
//  - A new face counts after it has been seen for `new_face_hold_us`. A
//    face that shows for one detection (a poster, a hand) moves nothing.
//  - With several faces, the largest one is followed.
//  - The crop is a square around the face, `side_per_face` face heights
//    wide. When the face comes nearer or goes away, the square follows, so
//    the head keeps its size.
//  - A small move is not followed (the dead zone): a new target is taken
//    only when the face moved more than `dead_zone` face heights, or its
//    size changed by more than `size_dead_zone`.
//  - The crop glides to its target: each frame closes a fixed share of the
//    distance for the time that passed. It never passes the target.
//  - When the face is gone for `lost_face_hold_us`, the crop glides back to
//    the middle of the camera picture, at its largest.
//
// The face boxes stay in this object. Nothing here stores them on disk,
// logs them or sends them.
//
// Threads: none of its own, and no lock. The owner (CameraFeed) calls it
// under its mutex.

#include "camera_layout.hpp"

#include <cstddef>
#include <cstdint>

namespace mello::video {

/// A face in the camera picture. `x` and `width` are fractions of the
/// picture width, `y` and `height` of its height. `x`, `y` is the top left.
struct FaceBox {
    float x = 0.0f;
    float y = 0.0f;
    float width = 0.0f;
    float height = 0.0f;
};

struct FaceMotionConfig {
    /// A new face must stay this long before the crop follows it.
    uint64_t new_face_hold_us = 1'000'000;
    /// The crop stays where it is this long after the face is gone.
    uint64_t lost_face_hold_us = 3'000'000;
    /// The side of the crop, in face heights.
    float side_per_face = 2.5f;
    /// The smallest crop, as a fraction of the camera height.
    float min_side = 0.30f;
    /// A move under this many face heights is not followed.
    float dead_zone = 0.25f;
    /// A size change under this share is not followed.
    float size_dead_zone = 0.15f;
    /// The time in which the crop closes 63 % of the distance to its target.
    float glide_seconds = 0.35f;
    /// How far the middle of the crop sits under the middle of the face
    /// box, in face heights. A face box holds the face, not the neck and
    /// the shoulders, so a crop on its middle leaves the chin at the edge.
    float centre_drop = 0.10f;
};

class FaceMotion {
public:
    /// `aspect` is the camera picture's width / height.
    explicit FaceMotion(float aspect, FaceMotionConfig config = {});

    /// The camera picture changed its shape (another camera).
    void set_aspect(float aspect);

    /// The detector's answer for one camera frame: `count` faces, 0 for none.
    void on_detection(const FaceBox* faces, size_t count, uint64_t now_us);

    /// The crop for a frame at `now_us`. Call it once per drawn frame, or
    /// more often: the glide depends on the time that passed, not on the
    /// number of calls.
    CameraCrop advance(uint64_t now_us);

    /// The crop goes back to the middle, at once, and every face is
    /// forgotten. For a camera that stops, and for follow turned off.
    void reset();

    /// The crop the glide goes to. For tests.
    CameraCrop target() const { return target_; }
    /// True while a face that passed the hold is followed.
    bool following() const { return following_; }

private:
    CameraCrop crop_for(const FaceBox& face) const;
    bool outside_dead_zone(const CameraCrop& next, float face_height) const;

    FaceMotionConfig config_;
    float aspect_ = 16.0f / 9.0f;

    CameraCrop current_{};
    CameraCrop target_{};
    uint64_t last_advance_us_ = 0;

    // A face is seen now, since `seen_since_us_`. It is followed when that
    // is `new_face_hold_us` ago.
    bool face_seen_ = false;
    bool following_ = false;
    uint64_t seen_since_us_ = 0;
    uint64_t last_seen_us_ = 0;
};

}  // namespace mello::video
