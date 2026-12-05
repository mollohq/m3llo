//! The quest card of a new crew (`handlers/quests.rs`, plans/crew-quests.md):
//! the server sends `zones.quests` beside its Stage, and the client puts the
//! card ahead of the Stage until every step is done and every gift opened.

use super::*;

const MADE_MS: i64 = 1_793_880_000_000;

fn clip_json(id: &str) -> serde_json::Value {
    serde_json::json!({
        "id": id, "type": "clip", "ts": MADE_MS,
        "data": {"event_id": id, "clip_id": id, "clip_type": "game", "clipper_name": "Max",
                 "duration_seconds": 30.0, "poster_url": format!("https://media.example/{id}.jpg"),
                 "media_url": format!("https://media.example/{id}.mp4")}
    })
}

/// A feed with quests owned by `owner`, the steps in `steps`, a game clip on
/// the server's Stage and the same clip in Clips (the server keeps it there
/// while quests show).
fn quests_feed(owner: &str, steps: serde_json::Value, gifts: serde_json::Value) -> FeedResponse {
    FeedResponse {
        crew_id: "crew-0".into(),
        zones: serde_json::from_value(serde_json::json!({
            "free_days": 7,
            "stage": {"kind": "game_clip", "entry": clip_json("hero")},
            "board": {"mode": "tabs"},
            "clips": [clip_json("hero"), clip_json("c1")],
            "people": {"member_count": 2, "open_seats": 3},
            "history": [],
            "quests": {"owner_id": owner, "made_ms": MADE_MS, "ends_ms": MADE_MS + 14 * 86_400_000,
                       "steps": steps, "gifts": gifts}
        }))
        .expect("a zones payload"),
    }
}

fn on_crew(h: &mut Harness) {
    app_with_crew_of(h, 2);
    set_roster(h, &[("user-1", "Test User"), ("u-ida", "Ida")]);
}

fn gift_states(h: &Harness) -> Vec<String> {
    let z = h.app().get_feed_zones();
    (0..z.quest_gifts.row_count())
        .filter_map(|i| z.quest_gifts.row_data(i))
        .map(|g| g.state.to_string())
        .collect()
}

#[test]
fn a_new_crew_shows_the_quest_card_ahead_of_the_stage() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", serde_json::json!({}), serde_json::json!({})),
    });
    let z = h.app().get_feed_zones();
    assert_eq!(z.stage.as_str(), "quests");
    assert_eq!(z.quest_count.as_str(), "1 / 5");
    assert_eq!(z.quest_rows.row_count(), 5);
    assert_eq!(
        gift_states(&h),
        ["ready", "locked", "locked", "locked", "locked"]
    );
    assert_eq!(
        z.clips.row_count(),
        2,
        "the Stage clip stays in Clips while the card holds the Stage"
    );
    assert_eq!(h.controls_labelled("Sealed gift, open it").len(), 1);
}

#[test]
fn a_live_stream_takes_the_stage_ahead_of_the_quest_card() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.app()
        .set_active_stream_cards(slint::ModelRc::new(slint::VecModel::from(vec![
            crate::StreamCardData::default(),
        ])));
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", serde_json::json!({}), serde_json::json!({})),
    });
    assert_eq!(h.app().get_feed_zones().stage.as_str(), "live");
}

fn clock_at(h: &Harness, ms: i64) {
    let clock = h.app().global::<crate::Clock>();
    clock.set_manual(true);
    clock.set_manual_now(ms);
    // Run the `changed` handlers and make new conditional elements, as the
    // event loop does between two frames.
    i_slint_backend_testing::mock_elapsed_time(std::time::Duration::ZERO);
}

/// A ready gift goes to the centre view: the back, the flip, the face of the
/// moment and the gift, the actions at rest. A click on the scrim brings it
/// back open, and only that gift is open (SEALED-REVEAL.md section 3).
#[test]
fn opening_a_gift_runs_the_reveal_and_opens_only_that_gift() {
    let mut h = Harness::new();
    on_crew(&mut h);
    let steps = serde_json::json!({"friend": {"done_ms": MADE_MS, "user_id": "u-ida", "name": "Ida",
                                              "invited_by": "user-1", "invited_by_name": "Test User"}});
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", steps.clone(), serde_json::json!({})),
    });
    assert_eq!(
        gift_states(&h),
        ["ready", "ready", "locked", "locked", "locked"]
    );
    clock_at(&h, 0);
    h.click_label("Sealed gift, open it");
    let ui = |h: &Harness| {
        h.app()
            .global::<crate::SealedUi>()
            .get_active_kind()
            .to_string()
    };
    assert_eq!(ui(&h), "quest");
    assert_eq!(
        h.app()
            .global::<crate::SealedUi>()
            .get_quest()
            .step
            .as_str(),
        "made",
        "the first ready gift"
    );
    let settings = h.settings();
    assert!(
        crate::sealed::opened_keys(&settings.borrow(), "crew-0").contains("quest:made:crew-0"),
        "the key is stored when the card leaves"
    );
    assert!(
        h.controls_labelled("Sealed gift, open it").is_empty(),
        "no other gift opens while one is in the centre"
    );

    clock_at(&h, 700);
    assert_eq!(
        (count_of(&h, "QuestBack"), count_of(&h, "QuestFace")),
        (1, 0)
    );
    clock_at(&h, 1400);
    assert_eq!(
        (count_of(&h, "QuestBack"), count_of(&h, "QuestFace")),
        (0, 1)
    );
    clock_at(&h, 2000);
    let texts = drawn_texts(&h);
    for t in ["Crew banner", "UNLOCKED", "2 / 5", "Made 5 November"] {
        assert!(texts.iter().any(|x| x == t), "{t} on the face: {texts:?}");
    }
    assert_eq!(
        h.controls_labelled("Game art").len(),
        1,
        "the actions show at rest"
    );
    assert_eq!(h.controls_labelled("Upload").len(), 1);

    h.click_label("Close");
    clock_at(&h, 2600);
    h.pump();
    assert_eq!(ui(&h), "");
    assert_eq!(
        gift_states(&h),
        ["open", "ready", "locked", "locked", "locked"]
    );
    assert_eq!(
        h.app()
            .get_feed_zones()
            .quest_gifts
            .row_data(0)
            .map(|g| g.label.to_string()),
        Some("BANNER".into()),
        "the name shows once the gift is open"
    );
    // A new feed load keeps it open.
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", steps.clone(), serde_json::json!({})),
    });
    assert_eq!(
        gift_states(&h),
        ["open", "ready", "locked", "locked", "locked"]
    );
    // So does a restart: the key is in the settings.
    let mut next = h.restart();
    on_crew(&mut next);
    next.emit(Event::FeedLoaded {
        response: quests_feed("user-1", steps, serde_json::json!({})),
    });
    assert_eq!(
        gift_states(&next),
        ["open", "ready", "locked", "locked", "locked"]
    );
}

/// At `ends_ms` the server stops sending `quests`. The card goes and the
/// server's Stage is back, with its clip out of Clips, gifts opened or not.
#[test]
fn the_card_goes_when_the_server_stops_sending_quests() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", serde_json::json!({}), serde_json::json!({})),
    });
    assert_eq!(h.app().get_feed_zones().stage.as_str(), "quests");
    let mut after = quests_feed("user-1", serde_json::json!({}), serde_json::json!({}));
    after.zones.quests = None;
    h.emit(Event::FeedLoaded { response: after });
    let z = h.app().get_feed_zones();
    assert_eq!(z.stage.as_str(), "card");
    assert_eq!(
        z.quest_gifts.row_count(),
        0,
        "no gift track without the card"
    );
    assert_eq!(z.clips.row_count(), 1);
    assert!(h.controls_labelled("Sealed gift, open it").is_empty());
}

/// An action on the face closes the view and asks for its screen.
#[test]
fn an_action_on_the_face_closes_the_view() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", serde_json::json!({}), serde_json::json!({})),
    });
    clock_at(&h, 0);
    h.click_label("Sealed gift, open it");
    clock_at(&h, 2000);
    h.click_label("Game art");
    assert!(
        h.app().global::<crate::SealedUi>().get_closing(),
        "the card goes back"
    );
}

#[test]
fn a_member_never_gets_a_key() {
    let mut h = Harness::new();
    on_crew(&mut h);
    let steps = serde_json::json!({"friend": {"done_ms": MADE_MS, "user_id": "user-1", "name": "Test User"}});
    h.emit(Event::FeedLoaded {
        response: quests_feed(
            "u-owner",
            steps,
            serde_json::json!({"invite_name": "brawlbros"}),
        ),
    });
    assert_eq!(
        gift_states(&h),
        ["ready", "open", "locked", "locked", "locked"]
    );
    assert!(
        h.controls_labelled("Sealed gift, open it").is_empty(),
        "only the owner opens a gift"
    );
    let row = h
        .app()
        .get_feed_zones()
        .quest_rows
        .row_data(1)
        .expect("row 2");
    assert_eq!(row.title.as_str(), "You joined");
}

#[test]
fn the_card_goes_when_every_step_is_done_and_every_gift_opened() {
    let mut h = Harness::new();
    on_crew(&mut h);
    for step in ["made", "friend", "call", "clip", "session"] {
        let key = crate::sealed::quest_key(step, "crew-0");
        let settings = h.settings();
        crate::sealed::mark_opened(
            &mut settings.borrow_mut(),
            "crew-0",
            &key,
            crate::head2head::now_ms(),
        );
    }
    let all = serde_json::json!({
        "friend": {"user_id": "u-ida"}, "call": {"user_ids": ["u-ida"]}, "clip": {"clip_id": "c1"}, "session": {"minutes": 40}
    });
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", all, serde_json::json!({})),
    });
    let z = h.app().get_feed_zones();
    assert_eq!(z.stage.as_str(), "card", "the server's Stage is back");
    assert_eq!(z.stage_card.id.as_str(), "hero");
    assert_eq!(
        z.clips.row_count(),
        1,
        "the Stage clip leaves Clips when it is on the Stage"
    );
}

#[test]
fn the_row_actions_do_what_they_say() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.settings().borrow_mut().share_game_activity = false;
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", serde_json::json!({}), serde_json::json!({})),
    });
    h.commands();

    h.click_label("Invite");
    assert!(
        h.commands()
            .iter()
            .any(|c| matches!(c, Command::CreateInviteCode { crew_id } if crew_id == "crew-0")),
        "Invite asks for a code; the share modal opens when it comes back"
    );

    h.click_label("Start voice");
    assert!(
        h.commands()
            .iter()
            .any(|c| matches!(c, Command::JoinVoice { .. })),
        "Start voice joins voice"
    );

    h.click_label("Game activity settings");
    assert!(h.app().get_settings_open(), "Settings opens");
    assert_eq!(h.app().get_settings_active_tab(), 3, "on the Games tab");
}

fn png_bytes() -> Vec<u8> {
    let img = image::RgbaImage::from_pixel(4, 2, image::Rgba([200, 120, 40, 255]));
    let mut out = std::io::Cursor::new(Vec::new());
    img.write_to(&mut out, image::ImageFormat::Png)
        .expect("a png in memory");
    out.into_inner()
}

fn fetches(cmds: &[Command]) -> Vec<String> {
    cmds.iter()
        .filter_map(|c| match c {
            Command::FetchMediaImage { url } => Some(url.clone()),
            _ => None,
        })
        .collect()
}

/// An uploaded banner is a media image: the open tile asks for it once and
/// shows it when it arrives.
#[test]
fn an_uploaded_banner_loads_into_its_open_tile() {
    let mut h = Harness::new();
    on_crew(&mut h);
    let url = "https://media.example/crew-banners/crew-0/b.jpg";
    {
        let settings = h.settings();
        crate::sealed::mark_opened(
            &mut settings.borrow_mut(),
            "crew-0",
            "quest:made:crew-0",
            crate::head2head::now_ms(),
        );
    }
    h.commands();
    h.emit(Event::FeedLoaded {
        response: quests_feed(
            "user-1",
            serde_json::json!({}),
            serde_json::json!({"banner_url": url}),
        ),
    });
    assert_eq!(
        fetches(&h.commands()),
        [url],
        "the banner is asked for once"
    );
    let tile = |h: &Harness| {
        h.app()
            .get_feed_zones()
            .quest_gifts
            .row_data(0)
            .expect("gift 1")
    };
    assert_eq!(tile(&h).state.as_str(), "open");
    assert!(!tile(&h).has_art, "nothing to draw before it arrives");
    h.emit(Event::FeedLoaded {
        response: quests_feed(
            "user-1",
            serde_json::json!({}),
            serde_json::json!({"banner_url": url}),
        ),
    });
    assert!(
        fetches(&h.commands()).is_empty(),
        "a fetch in flight is not asked again"
    );

    h.emit(Event::MediaImageLoaded {
        url: url.into(),
        bytes: png_bytes(),
    });
    assert!(tile(&h).has_art, "the banner draws in its tile");
    h.emit(Event::FeedLoaded {
        response: quests_feed(
            "user-1",
            serde_json::json!({}),
            serde_json::json!({"banner_url": url}),
        ),
    });
    assert!(
        fetches(&h.commands()).is_empty(),
        "a loaded image is not asked again"
    );
}

/// A fetch that failed is not asked again on every rebuild.
#[test]
fn a_failed_media_image_is_not_asked_again() {
    let mut h = Harness::new();
    on_crew(&mut h);
    let url = "https://media.example/crew-emoji/crew-0/gg.png";
    let all = serde_json::json!({"call": {"user_ids": ["u-ida"]}});
    {
        let settings = h.settings();
        crate::sealed::mark_opened(
            &mut settings.borrow_mut(),
            "crew-0",
            "quest:call:crew-0",
            crate::head2head::now_ms(),
        );
    }
    h.commands();
    h.emit(Event::FeedLoaded {
        response: quests_feed(
            "user-1",
            all.clone(),
            serde_json::json!({"emoji_count": 1, "first_emoji_url": url}),
        ),
    });
    assert_eq!(fetches(&h.commands()), [url]);
    h.emit(Event::MediaImageLoaded {
        url: url.into(),
        bytes: Vec::new(),
    });
    h.emit(Event::FeedLoaded {
        response: quests_feed(
            "user-1",
            all,
            serde_json::json!({"emoji_count": 1, "first_emoji_url": url}),
        ),
    });
    assert!(fetches(&h.commands()).is_empty());
    let emoji = h
        .app()
        .get_feed_zones()
        .quest_gifts
        .row_data(2)
        .expect("gift 3");
    assert_eq!(emoji.state.as_str(), "open");
    assert!(!emoji.has_art);
}

// ── 4c: the banner picker and the crew header ──────────────────────────────

fn picker(h: &Harness) -> crate::BannerPicker<'_> {
    h.app().global::<crate::BannerPicker>()
}

fn feed_with_session(owner: &str) -> FeedResponse {
    let mut f = quests_feed(owner, serde_json::json!({}), serde_json::json!({}));
    f.zones.sessions = vec![serde_json::from_value(serde_json::json!({
        "id": "s1", "type": "session", "ts": MADE_MS,
        "data": {"game_id": "steam-291550", "game_name": "Brawlhalla", "duration_min": 60, "player_ids": ["user-1"]}
    }))
    .expect("a session entry")];
    f
}

fn open_face_action(h: &mut Harness, label: &str) {
    clock_at(h, 0);
    h.click_label("Sealed gift, open it");
    clock_at(h, 2000);
    h.click_label(label);
}

#[test]
fn game_art_opens_the_picker_with_the_crews_games_and_save_sets_it() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.emit(Event::FeedLoaded {
        response: feed_with_session("user-1"),
    });
    open_face_action(&mut h, "Game art");
    assert!(picker(&h).get_open(), "the picker opens");
    assert_eq!(picker(&h).get_tab(), 0);
    let games: Vec<String> = picker(&h)
        .get_games()
        .iter()
        .map(|g| g.name.to_string())
        .collect();
    assert_eq!(
        games.first().map(String::as_str),
        Some("Brawlhalla"),
        "{games:?}"
    );
    assert_eq!(
        picker(&h).get_picked_id().as_str(),
        "steam-291550",
        "the first game is picked"
    );

    h.commands();
    h.click_label("Save");
    let sent = h.commands();
    assert!(
        sent.iter().any(
            |c| matches!(c, Command::SetCrewBannerGame { crew_id, game_id }
            if crew_id == "crew-0" && game_id == "steam-291550")
        ),
        "{sent:?}"
    );
    assert!(picker(&h).get_busy());

    h.emit(Event::CrewGiftFailed {
        crew_id: "crew-0".into(),
        gift: "banner".into(),
        reason: mello_core::events::GiftFailure::Code("OWNER_ONLY".into()),
    });
    assert!(
        picker(&h).get_open() && !picker(&h).get_busy(),
        "a failure keeps the picker"
    );
    assert_eq!(
        picker(&h).get_error().as_str(),
        "Only the owner sets the banner."
    );

    h.click_label("Save");
    h.emit(Event::CrewGiftChanged {
        crew_id: "crew-0".into(),
        gift: "banner".into(),
    });
    assert!(!picker(&h).get_open(), "a saved banner closes the picker");
}

#[test]
fn upload_opens_the_picker_on_your_image() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.emit(Event::FeedLoaded {
        response: feed_with_session("user-1"),
    });
    open_face_action(&mut h, "Upload");
    let bp = h.app().global::<crate::BannerPicker>();
    assert!(bp.get_open());
    assert_eq!(bp.get_tab(), 1);
    assert!(!bp.get_has_image(), "nothing chosen yet");
}

#[test]
fn the_search_finds_games_in_the_catalogue() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.emit(Event::FeedLoaded {
        response: feed_with_session("user-1"),
    });
    open_face_action(&mut h, "Game art");
    let bp = h.app().global::<crate::BannerPicker>();
    bp.invoke_search("rocket league".into());
    let hits: Vec<String> = bp
        .get_results()
        .iter()
        .map(|g| g.name.to_string())
        .collect();
    assert!(hits.iter().any(|n| n == "Rocket League"), "{hits:?}");
    assert!(
        bp.get_results().iter().all(|g| g.id.starts_with("igdb-")),
        "a catalogue game is an igdb- id for the art Worker"
    );
}

#[test]
fn an_uploaded_banner_shows_in_the_crew_header() {
    let mut h = Harness::new();
    on_crew(&mut h);
    let url = "https://media.example/crew-banners/crew-0/b.jpg";
    h.commands();
    let mut state = mello_core::crew_state::CrewState {
        crew_id: "crew-0".into(),
        name: "Crew 0".into(),
        ..Default::default()
    };
    state.banner = Some(mello_core::crew_state::CrewBanner {
        kind: "upload".into(),
        url: url.into(),
        version: 1,
        ..Default::default()
    });
    h.emit(Event::CrewStateLoaded { state });
    assert_eq!(fetches(&h.commands()), [url]);
    let crew = |h: &Harness| h.app().get_crews().row_data(0).expect("crew 0");
    assert!(!crew(&h).has_banner);
    h.emit(Event::MediaImageLoaded {
        url: url.into(),
        bytes: png_bytes(),
    });
    assert!(crew(&h).has_banner, "the header draws the banner");
    assert_eq!(crew(&h).banner_url.as_str(), url);
}

#[test]
fn a_banner_image_is_cropped_to_the_link_card_and_fits_the_limit() {
    let img = image::RgbaImage::from_fn(3000, 1000, |x, y| {
        image::Rgba([(x % 251) as u8, (y % 241) as u8, ((x * y) % 239) as u8, 255])
    });
    let mut png = std::io::Cursor::new(Vec::new());
    img.write_to(&mut png, image::ImageFormat::Png)
        .expect("png");
    let (jpeg, _, w, h) =
        crate::callbacks::banner_jpeg_for_test(&png.into_inner()).expect("a banner");
    assert_eq!((w, h), (1200, 630));
    assert!(jpeg.len() <= 400 << 10, "{} bytes", jpeg.len());
    assert_eq!(&jpeg[..2], &[0xFF, 0xD8], "a JPEG");
}

// ── 4d: the custom invite link ──────────────────────────────────────────────

fn names(h: &Harness) -> crate::InviteNamePicker<'_> {
    h.app().global::<crate::InviteNamePicker>()
}

fn friend_feed() -> FeedResponse {
    quests_feed(
        "user-1",
        serde_json::json!({"friend": {"done_ms": MADE_MS, "user_id": "u-ida", "name": "Ida"}}),
        serde_json::json!({}),
    )
}

/// Open the second gift (the link): the banner is opened first.
fn open_link_face(h: &mut Harness) {
    {
        let settings = h.settings();
        crate::sealed::mark_opened(
            &mut settings.borrow_mut(),
            "crew-0",
            "quest:made:crew-0",
            crate::head2head::now_ms(),
        );
    }
    h.emit(Event::FeedLoaded {
        response: friend_feed(),
    });
    open_face_action(h, "Set the link");
}

#[test]
fn set_the_link_checks_the_suggested_name_and_saves_a_free_one() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.commands();
    open_link_face(&mut h);
    assert!(names(&h).get_open());
    assert_eq!(
        names(&h).get_name().as_str(),
        "crew0",
        "a name made from the crew name"
    );
    let sent = h.commands();
    assert!(
        sent.iter()
            .any(|c| matches!(c, Command::CheckInviteName { name, .. } if name == "crew0")),
        "{sent:?}"
    );
    assert_eq!(names(&h).get_state().as_str(), "checking");

    // An answer for another name is old: it changes nothing.
    h.emit(Event::InviteNameChecked {
        crew_id: "crew-0".into(),
        name: "other".into(),
        state: "taken".into(),
    });
    assert_eq!(names(&h).get_state().as_str(), "checking");
    h.emit(Event::InviteNameChecked {
        crew_id: "crew-0".into(),
        name: "crew0".into(),
        state: "free".into(),
    });
    assert_eq!(names(&h).get_state().as_str(), "free");

    h.click_label("Save");
    assert!(
        h.commands()
            .iter()
            .any(|c| matches!(c, Command::SetInviteName { crew_id, name }
            if crew_id == "crew-0" && name == "crew0")),
        "Save sets the name"
    );
    h.emit(Event::CrewGiftChanged {
        crew_id: "crew-0".into(),
        gift: "link".into(),
    });
    assert!(!names(&h).get_open(), "a saved name closes the screen");
}

/// Save a free name in the link screen; the screen waits for the answer.
fn save_free_link_name(h: &mut Harness) {
    h.emit(Event::InviteNameChecked {
        crew_id: "crew-0".into(),
        name: "crew0".into(),
        state: "free".into(),
    });
    h.click_label("Save");
    assert!(names(h).get_busy(), "the screen waits for the server");
}

fn link_failed(h: &mut Harness, reason: mello_core::events::GiftFailure) -> String {
    h.emit(Event::CrewGiftFailed {
        crew_id: "crew-0".into(),
        gift: "link".into(),
        reason,
    });
    names(h).get_error().to_string()
}

/// A server error is a code. The client writes the message in the UI
/// language: "Name taken." in English, the pseudo text under qps.
#[test]
fn a_taken_name_reads_from_the_server_code_in_the_ui_language() {
    use crate::build_l10n::{pseudo, PSEUDO};
    use mello_core::events::GiftFailure;
    let mut h = Harness::new();
    on_crew(&mut h);
    open_link_face(&mut h);
    save_free_link_name(&mut h);
    let english = link_failed(&mut h, GiftFailure::Code("NAME_TAKEN".into()));
    assert_eq!(english, "Name taken.");

    // Save finds its control by the English label: save first.
    save_free_link_name(&mut h);
    crate::locale::select(PSEUDO).expect("select qps");
    let text = link_failed(&mut h, GiftFailure::Code("NAME_TAKEN".into()));
    crate::locale::select_source_language();
    assert_eq!(text, pseudo("Name taken."));
    assert_ne!(text, english);
}

/// OWNER_ONLY names the gift of the action.
#[test]
fn owner_only_on_the_link_names_the_invite_link() {
    let mut h = Harness::new();
    on_crew(&mut h);
    open_link_face(&mut h);
    save_free_link_name(&mut h);
    assert_eq!(
        link_failed(
            &mut h,
            mello_core::events::GiftFailure::Code("OWNER_ONLY".into())
        ),
        "Only the owner sets the invite link."
    );
}

/// An unknown code, and the English of an old server, show the generic
/// message: never the server text.
#[test]
fn an_unknown_code_shows_the_generic_message() {
    use mello_core::events::GiftFailure;
    let mut h = Harness::new();
    on_crew(&mut h);
    open_link_face(&mut h);
    save_free_link_name(&mut h);
    assert_eq!(
        link_failed(&mut h, GiftFailure::Code("SOMETHING_NEW".into())),
        "Something went wrong. Try again."
    );
    save_free_link_name(&mut h);
    assert_eq!(
        link_failed(&mut h, GiftFailure::Server("Name taken.".into())),
        "Something went wrong. Try again.",
        "an old server sends English, which the client does not show"
    );
}

#[test]
fn a_name_in_the_shape_of_a_code_is_refused_without_a_call() {
    let mut h = Harness::new();
    on_crew(&mut h);
    open_link_face(&mut h);
    h.commands();
    names(&h).set_name("abcd1234".into());
    names(&h).invoke_edited("abcd1234".into());
    assert_eq!(names(&h).get_state().as_str(), "not_allowed");
    assert!(
        h.commands().is_empty(),
        "no check for a name the server refuses"
    );
    assert!(h
        .controls_labelled("Save")
        .iter()
        .all(|c| !c.accessible_enabled().unwrap_or(true)));
}

#[test]
fn a_crew_with_a_custom_name_shares_that_link_and_a_copy_is_reported() {
    let mut h = Harness::new();
    on_crew(&mut h);
    let state = mello_core::crew_state::CrewState {
        crew_id: "crew-0".into(),
        name: "Crew 0".into(),
        invite_name: "brawlbros".into(),
        ..Default::default()
    };
    h.emit(Event::CrewStateLoaded { state });
    h.commands();
    h.app().invoke_invite_share_requested();
    assert!(h.app().get_invite_share_open());
    assert_eq!(
        h.app().get_invite_share_url().as_str(),
        "https://m3llo.app/join/brawlbros"
    );
    h.app().invoke_invite_copy_link();
    let sent = h.commands();
    assert!(
        !sent
            .iter()
            .any(|c| matches!(c, Command::CreateInviteCode { .. })),
        "no new code for a crew with a name"
    );
    assert!(
        sent.iter()
            .any(|c| matches!(c, Command::ReportInviteCopied { crew_id } if crew_id == "crew-0")),
        "{sent:?}"
    );
}

#[test]
fn the_invite_name_rule_matches_the_server() {
    use crate::callbacks::invite_name_ok_for_test as ok;
    for (name, want) in [
        ("brawlbros", true),
        ("bob-test-26", true),
        ("ab-cd1234", true),
        ("abc", true),
        ("ab", false),
        ("-ab", false),
        ("a--b", false),
        ("admin", false),
        ("abcd1234", false),
        ("abcd-1234", false),
        ("Brawl", false),
        ("brawl_bros", false),
    ] {
        assert_eq!(ok(name), want, "{name}");
    }
}

// ── 4e: crew emoji ──────────────────────────────────────────────────────────

fn emoji_ui(h: &Harness) -> crate::CrewEmojiUi<'_> {
    h.app().global::<crate::CrewEmojiUi>()
}

const GG: &str = "https://media.example/crew-emoji/crew-0/gg.png";

/// Crew state with the emoji :gg: (added by Ida) for the viewer, the owner.
fn crew_with_gg(h: &mut Harness) {
    h.app().set_user_id("user-1".into());
    let state = mello_core::crew_state::CrewState {
        crew_id: "crew-0".into(),
        name: "Crew 0".into(),
        my_role: 0,
        emoji: vec![mello_core::crew_state::CrewEmoji {
            id: "e1".into(),
            name: "gg".into(),
            url: GG.into(),
            added_by: "u-ida".into(),
            added_by_name: "Ida".into(),
            ..Default::default()
        }],
        ..Default::default()
    };
    h.emit(Event::CrewStateLoaded { state });
}

#[test]
fn crew_emoji_load_into_the_picker() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.commands();
    crew_with_gg(&mut h);
    assert_eq!(fetches(&h.commands()), [GG], "the image is asked for");
    let row = |h: &Harness| emoji_ui(h).get_emoji().row_data(0).expect(":gg:");
    assert_eq!(row(&h).name.as_str(), "gg");
    assert!(!row(&h).has_image);
    assert!(row(&h).can_remove, "the owner removes any emoji");
    assert_eq!(row(&h).added_by.as_str(), "Ida");
    assert_eq!(emoji_ui(&h).get_free(), 4);
    assert!(
        emoji_ui(&h).get_enabled(),
        "a crew with no quests in the feed has emoji"
    );
    h.emit(Event::MediaImageLoaded {
        url: GG.into(),
        bytes: png_bytes(),
    });
    assert!(row(&h).has_image, "the image arrives in the picker");
}

#[test]
fn a_crew_emoji_draws_in_reactions_and_alone_in_a_message() {
    let mut h = Harness::new();
    on_crew(&mut h);
    crew_with_gg(&mut h);
    h.emit(Event::MediaImageLoaded {
        url: GG.into(),
        bytes: png_bytes(),
    });
    let mut alone = chat_message_fixture("c1", "alice", 0);
    alone.content = ":gg:".into();
    alone.display_body = ":gg:".into();
    let mut words = chat_message_fixture("c2", "bob", 1);
    words.content = ":gg: nice".into();
    words.display_body = ":gg: nice".into();
    let mut unknown = chat_message_fixture("c3", "bob", 2);
    unknown.content = ":nope:".into();
    unknown.display_body = ":nope:".into();
    h.emit(Event::MessagesLoaded {
        messages: vec![alone, words, unknown],
        has_more_history: false,
    });
    h.emit(Event::ChatReactionsLoaded {
        crew_id: "crew-0".into(),
        items: vec![reaction_update(
            "c2",
            &[(":gg:", &["u-ida"]), ("🔥", &["user-1"])],
        )],
    });
    let rows = h.app().get_messages();
    let row = |id: &str| {
        (0..rows.row_count())
            .filter_map(|i| rows.row_data(i))
            .find(|r| r.message_id == id)
            .expect("row")
    };
    assert_eq!(
        row("c1").crew_emoji.row_count(),
        1,
        "one crew emoji alone draws big"
    );
    assert_eq!(row("c2").crew_emoji.row_count(), 0, "with words it is text");
    assert_eq!(
        row("c3").crew_emoji.row_count(),
        0,
        "an emoji the crew has not is text"
    );
    let chips: Vec<(String, bool)> = row("c2")
        .reactions
        .iter()
        .map(|r| (r.emoji.to_string(), r.has_image))
        .collect();
    assert!(chips.contains(&(":gg:".into(), true)), "{chips:?}");
    assert!(chips.contains(&("🔥".into(), false)), "{chips:?}");
}

#[test]
fn add_emoji_opens_the_screen_and_remove_sends_the_command() {
    let mut h = Harness::new();
    on_crew(&mut h);
    crew_with_gg(&mut h);
    {
        let settings = h.settings();
        for step in ["made", "friend"] {
            crate::sealed::mark_opened(
                &mut settings.borrow_mut(),
                "crew-0",
                &crate::sealed::quest_key(step, "crew-0"),
                crate::head2head::now_ms(),
            );
        }
    }
    h.emit(Event::FeedLoaded {
        response: quests_feed(
            "user-1",
            serde_json::json!({"friend": {"user_id": "u-ida"}, "call": {"user_ids": ["u-ida"]}}),
            serde_json::json!({"invite_name": "x1y2z", "banner_url": "u"}),
        ),
    });
    open_face_action(&mut h, "Add emoji");
    assert!(emoji_ui(&h).get_open(), "Add emoji opens the screen");
    // Wait a frame: the modal is a conditional element.
    i_slint_backend_testing::mock_elapsed_time(std::time::Duration::ZERO);
    h.commands();
    h.click_label("Remove :gg:");
    assert!(
        h.commands()
            .iter()
            .any(|c| matches!(c, Command::RemoveCrewEmoji { crew_id, name }
            if crew_id == "crew-0" && name == "gg")),
        "Remove sends the command"
    );

    emoji_ui(&h).set_busy(true);
    h.emit(Event::CrewGiftChanged {
        crew_id: "crew-0".into(),
        gift: "emoji".into(),
    });
    assert!(!emoji_ui(&h).get_open(), "an added emoji closes the screen");
}

#[test]
fn the_picker_offers_a_free_slot_that_opens_the_screen() {
    let mut h = Harness::new();
    on_crew(&mut h);
    crew_with_gg(&mut h);
    h.app().set_emoji_popover_open(true);
    i_slint_backend_testing::mock_elapsed_time(std::time::Duration::ZERO);
    assert_eq!(
        h.controls_labelled(":gg:").len(),
        1,
        "the crew's emoji are in the picker"
    );
    assert_eq!(
        h.controls_labelled("Add emoji").len(),
        4,
        "a + for each free slot"
    );
    h.click_label("Add emoji");
    assert!(emoji_ui(&h).get_open());
    assert!(!h.app().get_emoji_popover_open(), "the picker closes");
}

#[test]
fn an_emoji_image_is_a_square_png_and_names_follow_the_server() {
    let img = image::RgbaImage::from_pixel(300, 200, image::Rgba([10, 20, 30, 255]));
    let mut png = std::io::Cursor::new(Vec::new());
    img.write_to(&mut png, image::ImageFormat::Png)
        .expect("png");
    let (out, _, w, h) = crate::callbacks::emoji_png_for_test(&png.into_inner()).expect("an emoji");
    assert_eq!((w, h), (128, 128));
    assert_eq!(&out[1..4], b"PNG");
    use crate::callbacks::emoji_name_ok_for_test as ok;
    assert!(ok("gg") && ok("ida_rage") && ok("w45"));
    assert!(!ok("g") && !ok("Ida") && !ok("ida-rage") && !ok(&"a".repeat(25)));
}

/// A member's emoji slots open with the feed that has the first call done.
/// Crew state loaded before it, so only the feed load can open them (seen in
/// the quest journey, 2026-11-07).
#[test]
fn the_emoji_slots_open_with_the_feed_of_the_first_call() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.emit(Event::FeedLoaded {
        response: quests_feed("u-ida", serde_json::json!({}), serde_json::json!({})),
    });
    let enabled = |h: &Harness| h.app().global::<crate::CrewEmojiUi>().get_enabled();
    assert!(!enabled(&h), "no slots before the first call");
    h.emit(Event::FeedLoaded {
        response: quests_feed(
            "u-ida",
            serde_json::json!({"call": {"user_ids": ["u-ida", "user-1"]}}),
            serde_json::json!({}),
        ),
    });
    assert!(enabled(&h), "the feed of the first call opens the slots");
}

// ── Five steps, five gifts: gift 4 the cursors, gift 5 the OG badge ────────

fn mark_gifts_opened(h: &Harness, steps: &[&str]) {
    for step in steps {
        let key = crate::sealed::quest_key(step, "crew-0");
        let settings = h.settings();
        crate::sealed::mark_opened(
            &mut settings.borrow_mut(),
            "crew-0",
            &key,
            crate::head2head::now_ms(),
        );
    }
}

/// The card has five step rows and five gifts: a gift for each step.
/// Gift 4 is the cursors, gift 5 the OG badge.
#[test]
fn the_card_has_five_rows_and_five_gifts() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", serde_json::json!({}), serde_json::json!({})),
    });
    let z = h.app().get_feed_zones();
    assert_eq!(z.quest_count.as_str(), "1 / 5");
    assert_eq!(z.quest_rows.row_count(), 5);
    let rows: Vec<String> = z.quest_rows.iter().map(|r| r.name.to_string()).collect();
    assert_eq!(rows[4], "First session");
    let gifts: Vec<(String, String)> = z
        .quest_gifts
        .iter()
        .map(|g| (g.key.to_string(), g.content.to_string()))
        .collect();
    assert_eq!(
        gifts,
        [
            ("quest:made:crew-0".to_string(), "art".to_string()),
            ("quest:friend:crew-0".to_string(), "link".to_string()),
            ("quest:call:crew-0".to_string(), "emoji".to_string()),
            ("quest:clip:crew-0".to_string(), "cursors".to_string()),
            ("quest:session:crew-0".to_string(), "badge".to_string()),
        ]
    );
    assert_eq!(
        gift_states(&h),
        ["ready", "locked", "locked", "locked", "locked"]
    );
}

/// Step 5 done readies the OG badge for the owner: the face has the moment
/// of the first session and the badge.
#[test]
fn step_five_done_readies_the_og_badge() {
    let mut h = Harness::new();
    on_crew(&mut h);
    mark_gifts_opened(&h, &["made"]);
    let steps = serde_json::json!({"session": {"done_ms": MADE_MS, "game_id": "cs2", "game_name": "Counter-Strike 2",
                                               "minutes": 40, "user_ids": ["user-1", "u-ida"], "names": ["Test User", "Ida"]}});
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", steps, serde_json::json!({})),
    });
    let z = h.app().get_feed_zones();
    assert_eq!(z.stage.as_str(), "quests");
    assert_eq!(z.quest_count.as_str(), "2 / 5");
    let session = z.quest_rows.row_data(4).expect("row 5");
    assert!(session.done, "the row of step 5 is done");
    assert_eq!(
        gift_states(&h),
        ["open", "locked", "locked", "locked", "ready"]
    );
    let badge = z.quest_gifts.row_data(4).expect("gift 5");
    assert!(badge.can_open, "the owner opens the badge");
    assert_eq!(badge.reveal.step.as_str(), "session");
    assert_eq!(badge.reveal.content.as_str(), "badge");
    assert_eq!(badge.reveal.name.as_str(), "OG badge");
    assert_eq!(h.controls_labelled("Sealed gift, open it").len(), 1);
}

/// The card goes when every step is done and the owner opened the five
/// gifts. With four opened, the badge still waits.
#[test]
fn the_card_goes_with_five_gifts_opened() {
    let mut h = Harness::new();
    on_crew(&mut h);
    mark_gifts_opened(&h, &["made", "friend", "call", "clip"]);
    let all = serde_json::json!({
        "friend": {"user_id": "u-ida"}, "call": {"user_ids": ["u-ida"]}, "clip": {"clip_id": "c1"}, "session": {"minutes": 40}
    });
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", all.clone(), serde_json::json!({})),
    });
    assert_eq!(
        h.app().get_feed_zones().stage.as_str(),
        "quests",
        "the badge waits for the owner"
    );
    mark_gifts_opened(&h, &["session"]);
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", all, serde_json::json!({})),
    });
    let z = h.app().get_feed_zones();
    assert_eq!(z.stage.as_str(), "card", "the server's Stage is back");
    assert_eq!(z.quest_gifts.row_count(), 0);
}

/// An opened gift always draws something on its tile. A banner gift with no
/// banner (or one whose art is not loaded) and an emoji gift with no emoji
/// drew an empty tile, on origin/main too (Bob, 2026-12-03: "some opened
/// gifts dont show any icon"). They draw their fallback.
#[test]
fn an_opened_gift_with_nothing_in_it_draws_its_fallback() {
    let mut h = Harness::new();
    on_crew(&mut h);
    mark_gifts_opened(&h, &["made", "friend", "call"]);
    let steps = serde_json::json!({"friend": {"user_id": "u-ida"}, "call": {"user_ids": ["u-ida", "user-1"]}});
    h.emit(Event::FeedLoaded {
        response: quests_feed("user-1", steps, serde_json::json!({})),
    });
    assert_eq!(
        gift_states(&h),
        ["open", "open", "open", "locked", "locked"]
    );
    let fallbacks = ElementHandle::find_by_element_type_name(h.app(), "GiftFallback").count();
    assert_eq!(
        fallbacks, 2,
        "the banner and the emoji tile draw a fallback"
    );
}

// ── The OG badge is the user's, and the cursors open with a crew ─────────────

/// The OG badge state of the window: (me, has, hidden).
fn og(h: &Harness) -> (bool, bool, bool) {
    let g = h.app().global::<crate::OgBadge>();
    (g.get_me(), g.get_has(), g.get_hidden())
}

fn cursors_open(h: &Harness) -> bool {
    h.app().global::<crate::CursorCatalog>().get_unlocked()
}

fn og_state(badge: &str, members: &[(&str, bool)]) -> mello_core::crew_state::CrewState {
    mello_core::crew_state::CrewState {
        crew_id: "crew-0".into(),
        members: Some(
            members
                .iter()
                .map(|(id, og)| mello_core::crew_state::CrewMember {
                    user_id: (*id).into(),
                    username: (*id).into(),
                    og: *og,
                    ..Default::default()
                })
                .collect(),
        ),
        my_og_badge: badge.into(),
        ..Default::default()
    }
}

/// The viewer's own badge and the switch in Settings, Profile follow crew
/// state. The switch hides the badge on the server, for every crew.
#[test]
fn the_own_badge_and_its_switch_follow_crew_state() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.app().set_settings_open(true);
    h.app().set_settings_active_tab(0);
    assert!(
        h.controls_labelled("Show my OG badge").is_empty(),
        "no badge, no switch"
    );

    h.emit(Event::CrewStateLoaded {
        state: og_state("shown", &[("user-1", true), ("u-ida", false)]),
    });
    assert_eq!(og(&h), (true, true, false), "me, has, hidden");
    assert!(!h.controls_labelled("Show my OG badge").is_empty());

    h.emit(Event::CrewStateLoaded {
        state: og_state("hidden", &[("user-1", false), ("u-ida", false)]),
    });
    assert_eq!(
        og(&h),
        (false, true, true),
        "a hidden badge is not on the own avatar, and the user keeps it"
    );

    h.commands();
    h.app().global::<crate::OgBadge>().invoke_show_changed(true);
    assert!(
        h.commands()
            .iter()
            .any(|c| matches!(c, Command::SetOgBadgeHidden { hidden: false })),
        "the switch shows the badge again on the server"
    );
}

/// The sizes of the OG crowns in the window. A crown is as big as its avatar.
fn crowns(h: &Harness) -> Vec<f32> {
    ElementHandle::find_by_element_type_name(h.app(), "OgCrown")
        .map(|c| c.size().width)
        .collect()
}

/// Voice channels of the active crew with these members, by user id.
fn voice_members(h: &Harness, ids: &[&str]) {
    let members: Vec<crate::VoiceChannelMember> = ids
        .iter()
        .map(|id| crate::VoiceChannelMember {
            id: (*id).into(),
            name: (*id).into(),
            initials: "XX".into(),
            ..Default::default()
        })
        .collect();
    let ch = crate::VoiceChannelData {
        id: "ch-0".into(),
        name: "General".into(),
        is_default: true,
        member_count: members.len() as i32,
        members: std::rc::Rc::new(slint::VecModel::from(members)).into(),
        ..Default::default()
    };
    h.app()
        .set_voice_channels(std::rc::Rc::new(slint::VecModel::from(vec![ch])).into());
}

/// The crown follows the badge on every avatar of its user: the own avatar,
/// Settings, Profile, and a chat author. A hidden badge takes it off all of
/// them, and so does a member whose flag goes false.
#[test]
fn the_crown_follows_the_badge_and_the_switch_removes_it() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.emit(Event::MessagesLoaded {
        messages: vec![
            chat_message_fixture("c1", "ida", 0),
            chat_message_fixture("c2", "user-1", 1),
        ],
        has_more_history: false,
    });
    assert!(crowns(&h).is_empty(), "no badge, no crown");

    h.emit(Event::CrewStateLoaded {
        state: og_state("shown", &[("user-1", true), ("u-ida", true)]),
    });
    let shown = crowns(&h);
    assert!(
        shown.contains(&40.0) && shown.contains(&28.0),
        "the control bar and the chat authors wear it: {shown:?}"
    );

    // Settings, Profile: the 96 px avatar of the viewer wears it too.
    h.app().set_settings_open(true);
    h.app().set_settings_active_tab(0);
    assert!(
        crowns(&h).contains(&96.0),
        "Settings, Profile wears it: {:?}",
        crowns(&h)
    );

    h.emit(Event::CrewStateLoaded {
        state: og_state("hidden", &[("user-1", false), ("u-ida", false)]),
    });
    assert!(crowns(&h).is_empty(), "a hidden badge is on no avatar");
}

/// A member who shows the badge wears the crown in the voice list of the
/// crew panel, at its small size. A member without it wears none. Crew
/// state sets the voice channels again, so the members go in after it.
#[test]
fn a_member_with_the_badge_wears_the_crown_in_the_voice_list() {
    let mut h = Harness::new();
    on_crew(&mut h);
    let rows =
        |h: &Harness| ElementHandle::find_by_element_type_name(h.app(), "VcMemberRow").count();
    let small = |h: &Harness| crowns(h).iter().filter(|w| **w < 28.0).count();
    voice_members(&h, &["u-ida", "u-leo"]);
    assert_eq!(rows(&h), 2, "the voice list shows both members");
    assert_eq!(small(&h), 0, "no badge, no crown");

    h.emit(Event::CrewStateLoaded {
        state: og_state("", &[("u-ida", true), ("u-leo", false)]),
    });
    voice_members(&h, &["u-ida", "u-leo"]);
    assert_eq!(rows(&h), 2);
    assert_eq!(
        small(&h),
        1,
        "Ida wears it in her voice row, Leo does not: {:?}",
        crowns(&h)
    );

    h.emit(Event::CrewStateLoaded {
        state: og_state("", &[("u-ida", false), ("u-leo", false)]),
    });
    voice_members(&h, &["u-ida", "u-leo"]);
    assert_eq!(rows(&h), 2);
    assert_eq!(small(&h), 0, "Ida hid it: off her voice row");
}

/// A feed clip names its clipper and participants by user id, so their
/// avatars on the card can wear the crown.
#[test]
fn a_feed_clip_carries_the_user_ids_of_its_people() {
    let mut h = Harness::new();
    on_crew(&mut h);
    h.emit(Event::FeedLoaded {
        response: feed_of(vec![feed_entry(
            "clip-og",
            "clip",
            serde_json::json!({
                "duration_seconds": 12.0, "media_url": "/clips/x.wav",
                "actor_id": "u-ida", "clipper_name": "Ida",
                "participants": ["u-ida", "u-leo"], "participant_names": ["Ida", "Leo"],
            }),
        )]),
    });
    let clips = h.app().get_feed_zones().clips;
    let card = clips
        .iter()
        .find(|c| c.id == "clip-og")
        .expect("the clip card");
    assert_eq!(card.actor_id, "u-ida");
    assert_eq!(
        (card.part0_id.as_str(), card.part1_id.as_str()),
        ("u-ida", "u-leo")
    );
}

/// The cursors stay locked until a crew of the user opens them, from crew
/// state or the sidebar. System is always there.
#[test]
fn the_cursors_unlock_when_a_crew_opens_them() {
    let mut h = Harness::new();
    on_crew(&mut h);
    assert!(!cursors_open(&h));
    h.emit(Event::CrewStateLoaded {
        state: og_state("", &[("user-1", false)]),
    });
    assert!(!cursors_open(&h), "the crew has not done step 4");
    h.emit(Event::SidebarUpdated {
        crews: vec![mello_core::crew_state::CrewSidebarState {
            crew_id: "crew-0".into(),
            name: "Crew 0".into(),
            cursors: true,
            ..Default::default()
        }],
    });
    assert!(cursors_open(&h), "a crew of the user opens the cursors");
}
