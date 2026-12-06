//! Sharing a game clip outside the crew (CLIPS.md 16): SHARE in the clip
//! player opens the share dialog. COPY LINK asks the server for the link and
//! puts it on the clipboard. The member who shared the clip stops it; a
//! member in the clip and an admin take it down, with a second press. A
//! member in a clip that another member shares gets a corner toast.

use super::*;
use crate::ClipShareUi;

const MP4: &str = "http://127.0.0.1:9/g1.mp4";

fn ui(h: &Harness) -> ClipShareUi<'_> {
    h.app().global::<ClipShareUi>()
}

/// The feed of crew-0 with one game clip of `u-clipper`. `more` is merged
/// into the clip data. The viewer is "user-1".
fn clip_feed(more: serde_json::Value) -> FeedResponse {
    let mut data = serde_json::json!({
        "clip_id": "g1",
        "clip_type": "game",
        "actor_id": "u-clipper",
        "clipper_name": "ostkatt",
        "game": "Counter-Strike 2",
        "duration_seconds": 31.0,
        "width": 1920,
        "height": 1080,
        "poster_url": "http://127.0.0.1:9/g1.jpg",
        "media_url": MP4,
        "participants": ["u-clipper", "u-mate"],
        "participant_names": ["ostkatt", "fragshifu"],
    });
    if let (Some(d), Some(m)) = (data.as_object_mut(), more.as_object()) {
        for (k, v) in m {
            d.insert(k.clone(), v.clone());
        }
    }
    feed_for("crew-0", vec![feed_entry("evt-g1", "clip", data)])
}

fn with_feed(more: serde_json::Value) -> Harness {
    let mut h = Harness::new();
    logged_in_app(&mut h);
    // The Clips zone is under the board: a card outside the feed's clip is
    // absent from queries.
    tall_window(&h);
    h.emit(Event::FeedLoaded {
        response: clip_feed(more),
    });
    h.pump();
    let _ = h.commands();
    let _ = crate::clip_share::take_copied();
    h
}

fn the_card(h: &Harness) -> FeedCardData {
    find_clip_card(&zone_model(h)).expect("the game clip card")
}

/// Open the share dialog of the clip, as a press on SHARE does.
fn open_dialog(h: &mut Harness) {
    ui(h).invoke_open_for("evt-g1".into());
    h.pump();
}

fn link_commands(h: &mut Harness) -> Vec<String> {
    h.commands()
        .into_iter()
        .filter_map(|c| match c {
            Command::CreateClipLink { crew_id, clip_id } => {
                Some(format!("create {crew_id} {clip_id}"))
            }
            Command::EndClipLink { crew_id, clip_id } => Some(format!("end {crew_id} {clip_id}")),
            Command::ClipLinkUsed { share_id, target } => Some(format!("used {share_id} {target}")),
            _ => None,
        })
        .collect()
}

#[test]
fn share_in_the_player_opens_the_dialog_of_the_clip() {
    let mut h = with_feed(serde_json::json!({}));
    let card = the_card(&h);
    assert!(
        card.clip_can_share,
        "a clip with a roster: any member shares"
    );
    assert_eq!(card.clip_share_state, 0);
    assert_eq!(card.clip_id.as_str(), "g1");

    crate::game_clip_player::open(h.ctx(), &card);
    h.pump();
    let _ = h.commands();
    h.click_label("SHARE");
    assert!(ui(&h).get_open(), "SHARE opens the dialog");
    assert_eq!(ui(&h).get_clip_id().as_str(), "g1");
    assert_eq!(ui(&h).get_crew_id().as_str(), "crew-0");
    assert_eq!(ui(&h).get_clipper_name().as_str(), "ostkatt");
    assert_eq!(ui(&h).get_link().as_str(), "", "no link yet");
    let people: Vec<String> = ui(&h)
        .get_in_clip()
        .iter()
        .map(|p| p.name.to_string())
        .collect();
    assert_eq!(people, vec!["ostkatt", "fragshifu"]);
    // The clip stops under the dialog.
    assert!(h
        .commands()
        .iter()
        .any(|c| matches!(c, Command::SetGameClipPaused { paused: true })));

    h.click_label("Close");
    assert!(!ui(&h).get_open());
}

#[test]
fn copy_link_asks_for_the_link_and_fills_the_clipboard() {
    let mut h = with_feed(serde_json::json!({}));
    open_dialog(&mut h);
    h.click_label("Copy link");
    assert_eq!(link_commands(&mut h), vec!["create crew-0 g1"]);
    assert!(ui(&h).get_busy());
    assert!(
        crate::clip_share::take_copied().is_empty(),
        "nothing on the clipboard before the server answers"
    );
    // A second press while the call runs sends nothing.
    h.click_label("Copy link");
    assert!(link_commands(&mut h).is_empty());

    h.emit(Event::ClipLinkReady {
        crew_id: "crew-0".into(),
        clip_id: "g1".into(),
        share_id: "k7Qm2xVdAb".into(),
        url: "https://m3llo.app/c/k7Qm2xVdAb".into(),
        shared_by: "user-1".into(),
    });
    assert_eq!(
        crate::clip_share::take_copied(),
        vec!["https://m3llo.app/c/k7Qm2xVdAb"]
    );
    assert!(ui(&h).get_copied() && !ui(&h).get_busy());
    assert_eq!(ui(&h).get_link().as_str(), "m3llo.app/c/k7Qm2xVdAb");
    assert!(ui(&h).get_shared_by_me());
    assert_eq!(ui(&h).get_end_action(), 1, "the sharer can stop it");
    assert_eq!(link_commands(&mut h), vec!["used k7Qm2xVdAb copy"]);
}

/// Another member shared the clip a moment before this press: the server
/// answers with that member's link. The dialog does not say "by you" and
/// offers no stop. The feed load that follows fills in who shared it.
#[test]
fn a_link_that_another_member_made_is_not_shown_as_ones_own() {
    let mut h = with_feed(serde_json::json!({}));
    open_dialog(&mut h);
    h.click_label("Copy link");
    h.emit(Event::ClipLinkReady {
        crew_id: "crew-0".into(),
        clip_id: "g1".into(),
        share_id: "k7Qm2xVdAb".into(),
        url: "https://m3llo.app/c/k7Qm2xVdAb".into(),
        shared_by: "u-mate".into(),
    });
    assert_eq!(
        crate::clip_share::take_copied(),
        vec!["https://m3llo.app/c/k7Qm2xVdAb"],
        "the link is copied all the same"
    );
    assert!(!ui(&h).get_shared_by_me());
    assert!(h.controls_labelled("STOP SHARING").is_empty());
}

#[test]
fn the_member_who_shared_stops_with_one_press() {
    let mut h = with_feed(serde_json::json!({
        "share_id": "k7Qm2xVdAb", "shared_by": "user-1", "shared_by_name": "Test User", "shared_at": 1_796_000_000_000i64,
    }));
    let card = the_card(&h);
    assert_eq!(card.clip_share_state, 1);
    assert_eq!(card.clip_link.as_str(), "m3llo.app/c/k7Qm2xVdAb");
    assert!(card.clip_shared_by_me);
    assert_eq!(card.clip_end_action, 1);

    // The chip on the card opens the dialog.
    h.click_label("SHARED OUTSIDE");
    assert!(ui(&h).get_open());
    assert_eq!(ui(&h).get_link().as_str(), "m3llo.app/c/k7Qm2xVdAb");
    assert!(h.controls_labelled("TAKE IT DOWN").is_empty());
    h.click_label("STOP SHARING");
    assert_eq!(link_commands(&mut h), vec!["end crew-0 g1"]);

    h.emit(Event::ClipLinkEnded {
        crew_id: "crew-0".into(),
        clip_id: "g1".into(),
        blocked: false,
    });
    assert_eq!(
        ui(&h).get_link().as_str(),
        "",
        "the clip can be shared again"
    );
    assert!(!ui(&h).get_blocked() && !ui(&h).get_busy());
}

#[test]
fn a_member_in_the_clip_takes_it_down_with_a_second_press() {
    let mut h = with_feed(serde_json::json!({
        "participants": ["u-clipper", "user-1"],
        "participant_names": ["ostkatt", "Test User"],
        "share_id": "k7Qm2xVdAb", "shared_by": "u-mate", "shared_by_name": "fragshifu", "shared_at": 1_796_000_000_000i64,
    }));
    let card = the_card(&h);
    assert!(!card.clip_shared_by_me);
    assert_eq!(card.clip_end_action, 2);
    open_dialog(&mut h);
    assert!(h.controls_labelled("STOP SHARING").is_empty());

    h.click_label("TAKE IT DOWN");
    assert!(
        link_commands(&mut h).is_empty(),
        "the first press only arms it"
    );
    assert!(ui(&h).get_end_armed());
    h.click_label("SURE? TAKE IT DOWN");
    assert_eq!(link_commands(&mut h), vec!["end crew-0 g1"]);

    h.emit(Event::ClipLinkEnded {
        crew_id: "crew-0".into(),
        clip_id: "g1".into(),
        blocked: true,
    });
    assert!(ui(&h).get_blocked());
    assert!(h.controls_labelled("Copy link").is_empty());
}

/// Who sees which way back (the rule of `clip_share::share_view`).
#[test]
fn the_way_back_follows_the_part_of_the_member() {
    use crate::clip_share::share_view;
    let shared = |participants: serde_json::Value, shared_by: &str| {
        serde_json::json!({
            "clip_type": "game", "actor_id": "u-clipper", "media_url": MP4,
            "participants": participants, "share_id": "S", "shared_by": shared_by,
        })
    };
    let in_it = serde_json::json!(["u-clipper", "u-in"]);
    // (viewer, role, end action)
    for (viewer, role, want) in [
        ("u-sharer", 2, 1),
        ("u-clipper", 2, 2),
        ("u-in", 2, 2),
        ("u-admin", 1, 2),
        ("u-owner", 0, 2),
        ("u-other", 2, 0),
    ] {
        let v = share_view(&shared(in_it.clone(), "u-sharer"), viewer, role);
        assert_eq!((v.state, v.end_action), (1, want), "{viewer}");
        assert!(v.can_share, "{viewer} opens the dialog for the link");
    }
    // No roster: nobody knows who is in it, so every member takes it down.
    let v = share_view(&shared(serde_json::json!([]), "u-sharer"), "u-other", 2);
    assert_eq!(v.end_action, 2);

    // Not shared: any member for a clip with a roster, the clipper for one
    // with none, nobody before the video is up.
    let plain = |participants: serde_json::Value, media: &str| {
        serde_json::json!({
            "clip_type": "game", "actor_id": "u-clipper", "media_url": media, "participants": participants,
        })
    };
    assert!(share_view(&plain(in_it.clone(), MP4), "u-other", 2).can_share);
    assert!(!share_view(&plain(serde_json::json!([]), MP4), "u-other", 2).can_share);
    assert!(share_view(&plain(serde_json::json!([]), MP4), "u-clipper", 2).can_share);
    assert!(!share_view(&plain(in_it.clone(), ""), "u-clipper", 2).can_share);
    // Taken down: no share, no way back.
    let mut blocked = plain(in_it, MP4);
    blocked["share_blocked"] = serde_json::json!(true);
    let v = share_view(&blocked, "u-clipper", 0);
    assert_eq!((v.state, v.can_share, v.end_action), (2, false, 0));
    // A voice clip has no link.
    let voice =
        serde_json::json!({"clip_type": "voice", "actor_id": "u-clipper", "media_url": MP4});
    assert_eq!(share_view(&voice, "u-clipper", 0).state, 0);
    assert!(!share_view(&voice, "u-clipper", 0).can_share);
}

#[test]
fn a_clip_without_a_link_for_this_member_has_no_share_button() {
    // No roster, and the viewer is not the clipper.
    let mut h = with_feed(serde_json::json!({"participants": [], "participant_names": []}));
    let card = the_card(&h);
    assert!(!card.clip_can_share);
    crate::game_clip_player::open(h.ctx(), &card);
    h.pump();
    assert!(h.controls_labelled("SHARE").is_empty());
    // A link that was taken down: the card says so, and nothing opens.
    let mut h = with_feed(serde_json::json!({"share_blocked": true}));
    assert_eq!(the_card(&h).clip_share_state, 2);
    assert!(h.controls_labelled("SHARED OUTSIDE").is_empty());
    open_dialog(&mut h);
    assert!(!ui(&h).get_open());
}

#[test]
fn a_failed_call_says_why_and_allows_a_new_press() {
    let mut h = with_feed(serde_json::json!({}));
    open_dialog(&mut h);
    h.click_label("Copy link");
    let _ = h.commands();
    h.emit(Event::ClipLinkFailed {
        crew_id: "crew-0".into(),
        clip_id: "g1".into(),
        token: Some("CLIP_SHARE_BLOCKED".into()),
    });
    assert!(!ui(&h).get_busy());
    assert!(!ui(&h).get_error().is_empty());
    assert!(crate::clip_share::take_copied().is_empty());
    h.click_label("Copy link");
    assert_eq!(link_commands(&mut h), vec!["create crew-0 g1"]);
    assert_eq!(
        ui(&h).get_error().as_str(),
        "",
        "a new press clears the text"
    );
}

/// A feed reload while the dialog is open: the dialog follows the clip.
#[test]
fn the_open_dialog_follows_the_feed() {
    let mut h = with_feed(serde_json::json!({}));
    open_dialog(&mut h);
    assert_eq!(ui(&h).get_link().as_str(), "");
    h.emit(Event::FeedLoaded {
        response: clip_feed(serde_json::json!({
            "share_id": "k7Qm2xVdAb", "shared_by": "u-mate", "shared_by_name": "fragshifu", "shared_at": 1_796_000_000_000i64,
        })),
    });
    assert_eq!(ui(&h).get_link().as_str(), "m3llo.app/c/k7Qm2xVdAb");
    assert_eq!(ui(&h).get_shared_by_name().as_str(), "fragshifu");
    h.emit(Event::FeedLoaded {
        response: clip_feed(serde_json::json!({"share_blocked": true})),
    });
    assert!(ui(&h).get_blocked());
}

fn shared_event(shared_by: &str, in_clip: &[&str]) -> Event {
    Event::CrewEventReceived {
        event: mello_core::crew_state::CrewEvent {
            crew_id: "crew-0".into(),
            event: "clip_shared".into(),
            data: serde_json::json!({"clip_id": "g1", "shared_by": shared_by, "in_clip": in_clip}),
        },
    }
}

#[test]
fn a_member_in_a_shared_clip_gets_a_corner_toast() {
    let mut h = with_feed(serde_json::json!({
        "participants": ["u-clipper", "user-1"],
        "participant_names": ["ostkatt", "Test User"],
        "share_id": "k7Qm2xVdAb", "shared_by": "u-mate", "shared_by_name": "fragshifu", "shared_at": 1_796_000_000_000i64,
    }));
    h.emit(shared_event("u-mate", &["u-clipper", "user-1"]));
    assert!(ui(&h).get_toast_open());
    assert!(!ui(&h).get_open(), "a toast, never the dialog");
    // The crew state does not load again for it.
    assert!(!h
        .commands()
        .iter()
        .any(|c| matches!(c, Command::SetActiveCrew { .. })));
    // VIEW opens the dialog of the clip, where the way back is.
    h.click_label("View");
    assert!(ui(&h).get_open() && !ui(&h).get_toast_open());
    assert_eq!(ui(&h).get_end_action(), 2);
}

#[test]
fn no_toast_for_the_sharer_or_for_a_member_not_in_the_clip() {
    let mut h = with_feed(serde_json::json!({}));
    h.emit(shared_event("user-1", &["u-clipper", "user-1"]));
    assert!(!ui(&h).get_toast_open(), "the sharer knows");
    h.emit(shared_event("u-mate", &["u-clipper", "u-mate"]));
    assert!(!ui(&h).get_toast_open(), "not in the clip");
    // Another crew than the open one.
    let mut other = shared_event("u-mate", &["user-1"]);
    if let Event::CrewEventReceived { event } = &mut other {
        event.crew_id = "crew-9".into();
    }
    h.emit(other);
    assert!(!ui(&h).get_toast_open());
}
