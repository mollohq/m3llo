use std::rc::Rc;

use base64::Engine as _;
use mello_core::{decode_clip_waveform, Command, Event};
use slint::{ComponentHandle, Model, ModelRc, VecModel};

use crate::app_context::AppContext;
use crate::converters::{avatar_color_index, make_initials};
use crate::head2head::{self, Person};
use crate::sealed::{self, Seal};
use crate::{
    FeedCardData, MainWindow, RecapAwardRow, RecapBeltHeldRow, RecapBeltMovedRow, RecapClip,
    RecapGameRow, RecapHeldTitle, RecapLbRow, RecapPerson, RecentGameTile,
};

pub(super) fn normalized_entry_data(raw: &serde_json::Value) -> serde_json::Value {
    if raw.is_object() {
        return raw.clone();
    }

    if let Some(encoded) = raw.as_str() {
        if let Ok(decoded) = base64::engine::general_purpose::STANDARD.decode(encoded) {
            if let Ok(parsed) = serde_json::from_slice::<serde_json::Value>(&decoded) {
                if parsed.is_object() {
                    return parsed;
                }
            }
        }
    }

    serde_json::Value::Object(serde_json::Map::new())
}

// The server feed type collapses the backend event type (session covers
// voice/game/stream). The copy helpers
// below still key off the backend type, so recover it from the payload fields.
// member_joined and member_left carry identical data, so leaves fold into the
// join copy path; everything else is distinguishable.
fn derive_backend_type(feed_type: &str, data: &serde_json::Value) -> &'static str {
    match feed_type {
        "clip" => "clip",
        "recap" => "weekly_recap",
        "session-preview" => "stream_session",
        "session" => {
            if data.get("channel_name").is_some() {
                "voice_session"
            } else if data.get("game_name").is_some() || data.get("player_names").is_some() {
                "game_session"
            } else {
                "stream_session"
            }
        }
        "daily-recap" => "daily_recap",
        _ => "",
    }
}

fn extract_actor(tr: &crate::Tr<'_>, data: &serde_json::Value, backend_type: &str) -> String {
    match backend_type {
        "stream_session" => data
            .get("streamer_name")
            .and_then(|v| v.as_str())
            .map(String::from)
            .unwrap_or_else(|| tr.get_someone().into()),
        "weekly_recap" => data
            .get("most_active")
            .or_else(|| data.get("mvp"))
            .and_then(|v| v.as_str())
            .unwrap_or("")
            .to_string(),
        "clip" => data
            .get("clipper_name")
            .and_then(|v| v.as_str())
            .or_else(|| {
                data.get("participant_names")
                    .and_then(|v| v.as_array())
                    .and_then(|a| a.first())
                    .and_then(|v| v.as_str())
            })
            .unwrap_or("")
            .to_string(),
        _ => data
            .get("participant_names")
            .and_then(|v| v.as_array())
            .and_then(|a| a.first())
            .and_then(|v| v.as_str())
            .unwrap_or("")
            .to_string(),
    }
}

fn extract_title(
    tr: &crate::Tr<'_>,
    data: &serde_json::Value,
    backend_type: &str,
    actor: &str,
) -> String {
    let names_of = |key: &str| -> String {
        let names: Vec<String> = data
            .get(key)
            .and_then(|v| v.as_array())
            .map(|a| {
                a.iter()
                    .filter_map(|v| v.as_str().map(String::from))
                    .collect()
            })
            .unwrap_or_default();
        crate::l10n_format::list_comma(tr, &names)
    };
    match backend_type {
        "clip" => {
            if actor.is_empty() {
                tr.get_feed_someone_clipped().into()
            } else {
                tr.invoke_feed_clipped(actor.into()).into()
            }
        }
        "voice_session" => {
            let ch: slint::SharedString = data
                .get("channel_name")
                .and_then(|v| v.as_str())
                .map(slint::SharedString::from)
                .unwrap_or_else(|| tr.get_voice_channel_fallback());
            let names = names_of("participant_names");
            if names.is_empty() {
                tr.invoke_feed_voice_session_in(ch).into()
            } else {
                tr.invoke_feed_names_in_channel(names.into(), ch).into()
            }
        }
        "stream_session" => match data.get("title").and_then(|v| v.as_str()) {
            Some(title) => tr.invoke_feed_streamed(actor.into(), title.into()).into(),
            None => tr.invoke_feed_streamed_a_stream(actor.into()).into(),
        },
        "game_session" => {
            let game = data.get("game_name").and_then(|v| v.as_str());
            let names = names_of("player_names");
            // Telemetry record/streak (spec 18), appended when present.
            let wins = data.get("wins").and_then(|v| v.as_u64()).unwrap_or(0);
            let losses = data.get("losses").and_then(|v| v.as_u64()).unwrap_or(0);
            let streak = data
                .get("streak_after")
                .and_then(|v| v.as_i64())
                .unwrap_or(0);
            let played: String = match (names.is_empty(), game) {
                (true, Some(g)) => tr.invoke_feed_played(g.into()),
                (true, None) => tr.get_feed_played_a_game(),
                (false, Some(g)) => tr.invoke_feed_names_played(names.into(), g.into()),
                (false, None) => tr.invoke_feed_names_played_a_game(names.into()),
            }
            .into();
            if wins > 0 || losses > 0 {
                let record: String = tr.invoke_record_dash_w_l(wins as i32, losses as i32).into();
                let record: String = if streak >= 2 {
                    tr.invoke_feed_record_streak(
                        record.into(),
                        tr.invoke_feed_win_streak(streak as i32),
                    )
                    .into()
                } else if streak <= -2 {
                    tr.invoke_feed_record_streak(
                        record.into(),
                        tr.invoke_feed_loss_skid((-streak) as i32),
                    )
                    .into()
                } else {
                    record
                };
                crate::l10n_format::dot_pair(tr, &played, &record)
            } else {
                played
            }
        }
        "weekly_recap" => {
            let hangout = recap_lead_minutes(data);
            // Clips-only week: lead with the clip count, not "0m".
            let clips = data.get("clip_count").and_then(|v| v.as_i64()).unwrap_or(0);
            if hangout <= 0.0 && clips > 0 {
                return tr.invoke_clips(clips as i32).into();
            }
            crate::l10n_format::duration_hours_decimal_short(tr, hangout)
        }
        // The hangout time of the day, the first number of the daily recap.
        "daily_recap" => {
            let min = data.get("total_min").and_then(|v| v.as_i64()).unwrap_or(0);
            crate::l10n_format::duration_hm_short(tr, min)
        }
        _ => String::new(),
    }
}

/// The start of the recap week. `week_start_ms` is the server's name for it;
/// recaps stored before it have `week_start`, and the oldest only `week_end`.
/// 0 when none is there.
pub(super) fn recap_week_start_ms(data: &serde_json::Value) -> i64 {
    let num = |k: &str| data.get(k).and_then(|v| v.as_i64()).filter(|&n| n > 0);
    num("week_start_ms")
        .or_else(|| num("week_start"))
        .or_else(|| num("week_end").map(|e| e - 7 * 24 * 60 * 60 * 1000))
        .unwrap_or(0)
}

/// Minutes the recap card leads with: `total_min` (voice, stream and game), or
/// `total_hangout_min` for recaps stored before `total_min` existed.
fn recap_lead_minutes(data: &serde_json::Value) -> f64 {
    let num = |k: &str| data.get(k).and_then(|v| v.as_f64()).unwrap_or(0.0);
    let total = num("total_min");
    if total > 0.0 {
        total
    } else {
        num("total_hangout_min")
    }
}

/// The kind of a clip in words, from `clip_type` of the clip data. A clip
/// with no kind is a voice clip. An unknown kind is data and shows as it is.
pub(super) fn clip_kind_text(tr: &crate::Tr<'_>, data: &serde_json::Value) -> String {
    match data.get("clip_type").and_then(|v| v.as_str()) {
        None | Some("voice") => tr.get_clip_kind_voice().into(),
        Some("game") => tr.get_clip_kind_game().into(),
        Some(other) => other.to_string(),
    }
}

fn extract_subtitle(tr: &crate::Tr<'_>, data: &serde_json::Value, backend_type: &str) -> String {
    match backend_type {
        "weekly_recap" => {
            // Empty when no clips, so the recap card hides the "Clips" row. Also
            // empty on a clips-only week, where the title already is the count.
            let clips = data.get("clip_count").and_then(|v| v.as_i64()).unwrap_or(0);
            if clips > 0 && recap_lead_minutes(data) > 0.0 {
                clips.to_string()
            } else {
                String::new()
            }
        }
        "clip" => {
            let clip_type = clip_kind_text(tr, data);
            let game = data.get("game").and_then(|v| v.as_str()).unwrap_or("");
            if game.is_empty() {
                clip_type
            } else {
                crate::l10n_format::dot_pair(tr, &clip_type, game)
            }
        }
        _ => String::new(),
    }
}

fn waveform_from_data(data: &serde_json::Value) -> ModelRc<f32> {
    let peaks = data
        .get("waveform")
        .and_then(|v| v.as_str())
        .map(decode_clip_waveform)
        .unwrap_or_default();
    ModelRc::new(slint::VecModel::from(peaks))
}

/// Run `f` with the seal of the active crew: the belts the user opened, and
/// the time. Sealed belts and recaps are drawn from it (`sealed.rs`).
fn with_seal<R>(ctx: &AppContext, f: impl FnOnce(&Seal) -> R) -> R {
    let crew = ctx.app.get_active_crew_id().to_string();
    let opened = sealed::opened_keys(&ctx.settings.borrow(), &crew);
    let is_open = |k: &str| opened.contains(k);
    let own_since_ms = ctx
        .settings
        .borrow()
        .own_seal_since
        .get(&crew)
        .copied()
        .unwrap_or(0);
    f(&Seal {
        enabled: true,
        now_ms: head2head::now_ms(),
        opened: &is_open,
        crew_id: &crew,
        own_since_ms,
    })
}

/// The viewer and the roster of the active crew, for naming the user ids of
/// the head2head entry.
pub(super) fn h2h_roster(ctx: &AppContext) -> (Person, Vec<Person>) {
    let viewer = Person::new(
        ctx.app.get_user_id().as_str(),
        ctx.app.get_user_name().as_str(),
    );
    let model = ctx.app.get_members();
    let members: Vec<Person> = (0..model.row_count())
        .filter_map(|i| model.row_data(i))
        .map(|m| Person {
            hue: avatar_color_index(m.id.as_str()),
            id: m.id.to_string(),
            name: m.name.to_string(),
            initials: m.initials.to_string(),
        })
        .collect();
    (viewer, members)
}

/// The head2head of the crew for the zones (`zones.head2head`): the crew's
/// data (titles, members, seats, own chips), and the belt hero of the Stage
/// when a belt moved within the news window (`BeltMove::is_news`).
/// The chase of the You strip from the head2head data of the zones.
pub(super) fn head2head_chase(
    ctx: &AppContext,
    raw: &serde_json::Value,
) -> Option<head2head::chase::Chase> {
    let data = normalized_entry_data(raw);
    let (viewer, members) = h2h_roster(ctx);
    let roster = |id: &str| -> Person {
        if id == viewer.id {
            return viewer.clone();
        }
        members
            .iter()
            .find(|m| m.id == id)
            .cloned()
            .unwrap_or_else(|| Person::unknown(&ctx.app.global::<crate::Tr>(), id))
    };
    head2head::chase::chase(&ctx.app.global::<crate::Tr>(), &data, &viewer, &roster)
}

/// Every pair of the viewer for the Head2head tab of the You view.
pub(super) fn head2head_view_pairs(
    ctx: &AppContext,
    raw: &serde_json::Value,
) -> Vec<head2head::ViewPair> {
    let data = normalized_entry_data(raw);
    let (viewer, members) = h2h_roster(ctx);
    let roster = |id: &str| -> Person {
        if id == viewer.id {
            return viewer.clone();
        }
        members
            .iter()
            .find(|m| m.id == id)
            .cloned()
            .unwrap_or_else(|| Person::unknown(&ctx.app.global::<crate::Tr>(), id))
    };
    head2head::view_pairs(
        &ctx.app.global::<crate::Tr>(),
        &data,
        &viewer,
        &roster,
        head2head::now_ms(),
    )
}

pub(super) fn head2head_zone(
    ctx: &AppContext,
    raw: &serde_json::Value,
) -> Option<(Option<FeedCardData>, crate::Head2headData)> {
    let data = normalized_entry_data(raw);
    let (viewer, members) = h2h_roster(ctx);
    let roster = |id: &str| -> Person {
        if id == viewer.id {
            return viewer.clone();
        }
        members
            .iter()
            .find(|m| m.id == id)
            .cloned()
            .unwrap_or_else(|| Person::unknown(&ctx.app.global::<crate::Tr>(), id))
    };
    let now_ms = head2head::now_ms();
    // Unread rule: a move after the viewer's previous open of this feed.
    // With no baseline (feed not opened through a crew select) nothing is
    // unread.
    let seen_ms = ctx
        .settings
        .borrow()
        .feed_baseline_ms
        .get(ctx.app.get_active_crew_id().as_str())
        .copied()
        .unwrap_or(i64::MAX);
    // An opened belt does not mark its title unread.
    let opened = sealed::opened_keys(
        &ctx.settings.borrow(),
        ctx.app.get_active_crew_id().as_str(),
    );
    let is_open = |k: &str| opened.contains(k);
    let model = head2head::build_rows_sealed(
        &ctx.app.global::<crate::Tr>(),
        &data,
        &viewer,
        &roster,
        now_ms,
        seen_ms,
        &is_open,
    )?;
    // The own chips of a new crew are sealed for 7 days from the first time
    // they show (the day 0 reveal).
    if model.chips.iter().any(|c| c.own.is_some()) {
        let crew = ctx.app.get_active_crew_id().to_string();
        if !crew.is_empty() {
            let mut s = ctx.settings.borrow_mut();
            if sealed::own_since(&mut s, &crew, now_ms).1 {
                s.save();
            }
        }
    }
    // The octagons wear the avatar the app already loaded for the user id,
    // and fall back to initials. A late avatar builds the zones again.
    let cache = ctx.avatar_cache.borrow();
    let avatar = |id: &str| cache.get(id).cloned();
    let crew = with_seal(ctx, |seal| {
        head2head::to_slint_sealed(&ctx.app.global::<crate::Tr>(), &model, &avatar, seal)
    });
    let tr = ctx.app.global::<crate::Tr>();
    let belt = head2head::belt_hero_data(&tr, &model, now_ms, &avatar).map(|hero| FeedCardData {
        id: "head2head-belt".into(),
        card_type: "head2head".into(),
        head2head: hero,
        ..Default::default()
    });
    Some((belt, crew))
}

/// The joins of a feed response: one for each member who joined in the last
/// 24 hours, newest first, three at most (CLIPS 7). The People zone draws them
/// (`zones::people_joined`).
pub(super) fn join_cards(
    ctx: &AppContext,
    joins: &[mello_core::crew_events::FeedJoin],
) -> Vec<FeedCardData> {
    let (viewer, members) = h2h_roster(ctx);
    let known = |id: &str| -> Option<&Person> {
        if id == viewer.id {
            Some(&viewer)
        } else {
            members.iter().find(|m| m.id == id)
        }
    };
    let name_of = |id: &str| -> Option<String> {
        known(id)
            .map(|p| p.name.clone())
            .filter(|n| !n.trim().is_empty())
    };
    let now_ms = crate::converters::current_time_ms();
    let cache = ctx.avatar_cache.borrow();
    // The members this user already greeted from a card, in this crew.
    let said: Vec<String> = ctx
        .settings
        .borrow()
        .said_hi
        .get(ctx.app.get_active_crew_id().as_str())
        .cloned()
        .unwrap_or_default();
    crate::joined_line::rows(
        &ctx.app.global::<crate::Tr>(),
        joins,
        &viewer.id,
        now_ms,
        mello_core::crew_events::local_tz_offset_min(now_ms),
        &name_of,
    )
    .into_iter()
    .map(|r| {
        let person = known(&r.user_id)
            .cloned()
            .unwrap_or_else(|| Person::new(&r.user_id, &r.name));
        let avatar = cache.get(&r.user_id).cloned();
        FeedCardData {
            id: format!("joined-{}", r.user_id).into(),
            card_type: "joined".into(),
            title: crate::joined_line::joined_title(&ctx.app.global::<crate::Tr>(), &r.name).into(),
            subtitle: r.invited.into(),
            timestamp: r.when.into(),
            actor_id: r.user_id.as_str().into(),
            actor_name: r.name.into(),
            actor_initials: person.initials.into(),
            actor_hue_index: person.hue,
            actor_has_avatar: avatar.is_some(),
            actor_avatar: avatar.unwrap_or_default(),
            said_hi: said.contains(&r.user_id),
            ..Default::default()
        }
    })
    .collect()
}

/// Build the zones again: the member list and the feed load in no fixed
/// order, and the zones name members from the list. Called when the member
/// list is set.
pub(super) fn rebuild_roster_cards(ctx: &AppContext) {
    super::zones::refresh(ctx);
}

/// A member's avatar loaded: build the zones again, so every octagon, clip
/// and session of that member wears it. An avatar of a user outside the
/// active crew changes nothing on the feed.
pub(super) fn refresh_avatar_cards(ctx: &AppContext, user_id: &str) {
    let in_crew = user_id == ctx.app.get_user_id().as_str()
        || ctx
            .app
            .get_members()
            .iter()
            .any(|m| m.id.as_str() == user_id);
    if in_crew {
        super::zones::refresh(ctx);
    }
}

/// Build the zones again after a belt or a recap opened (`sealed.rs`): an
/// opened card is not sealed any more.
pub(super) fn refresh_sealed_cards(ctx: &AppContext) {
    super::zones::refresh(ctx);
}

/// The octagon of a user: the loaded avatar, else the initials.
pub(super) fn live_person(ctx: &AppContext, person: &Person) -> crate::H2hPerson {
    let cache = ctx.avatar_cache.borrow();
    let mut avatar = cache.get(&person.id).cloned();
    if avatar.is_none()
        && person.id == ctx.app.get_user_id().as_str()
        && ctx.app.get_has_user_avatar()
    {
        avatar = Some(ctx.app.get_user_avatar());
    }
    crate::H2hPerson {
        id: person.id.as_str().into(),
        name: person.name.as_str().into(),
        initials: person.initials.as_str().into(),
        hue_index: person.hue,
        has_avatar: avatar.is_some(),
        avatar: avatar.unwrap_or_default(),
    }
}

/// "Bob", "Bob and Jonas", "Bob, Jonas and Sara", "Bob, Jonas, Sara +2".
fn names_line(tr: &crate::Tr<'_>, names: &[String]) -> String {
    if names.len() <= 3 {
        crate::l10n_format::list_and(tr, names)
    } else {
        crate::l10n_format::list_plus(tr, &names[..3], names.len() - 3)
    }
}

/// The most octagons a live session card draws before the "+N".
const LIVE_OCTAGONS: usize = 5;

/// One card for each game that the viewer or a crewmate plays now. Built from
/// the presence state (`live_session`), not from the ledger.
pub(crate) fn live_session_cards(ctx: &AppContext) -> Vec<FeedCardData> {
    let viewer_id = ctx.app.get_user_id().to_string();
    let groups = ctx.live_games.borrow().groups(&viewer_id);
    if groups.is_empty() || ctx.app.get_active_crew_id().is_empty() {
        return Vec::new();
    }
    let (viewer, members) = h2h_roster(ctx);
    let now_ms = crate::converters::current_time_ms();
    groups
        .into_iter()
        .map(|g| {
            let people: Vec<Person> = g
                .user_ids
                .iter()
                .map(|id| {
                    if *id == viewer.id {
                        viewer.clone()
                    } else {
                        members
                            .iter()
                            .find(|m| m.id == *id)
                            .cloned()
                            .unwrap_or_else(|| Person::unknown(&ctx.app.global::<crate::Tr>(), id))
                    }
                })
                .collect();
            let names: Vec<String> = people.iter().map(|p| p.name.clone()).collect();
            let shown: Vec<crate::H2hPerson> = people
                .iter()
                .take(LIVE_OCTAGONS)
                .map(|p| live_person(ctx, p))
                .collect();
            let min = crate::live_session::since_min(g.started_ms, now_ms);

            let (game_id, _, _) = resolve_game_meta(ctx, &g.game_id, &g.game_name);
            // The shared art ladder: the same ids and order as every tile.
            // The 40 px square: the icon slot.
            let art = crate::game_icons::resolve_tile_art_slot(
                ctx,
                &g.game_id,
                &game_id,
                &g.game_name,
                mello_core::art::ArtSlot::Icon,
            );
            let (game_icon, game_has_icon) = (art.icon, art.has_icon);
            let (game_capsule, game_has_capsule) = (art.capsule, art.has_capsule);
            // Poster art for the wide slot: only a game installed on this
            // device has it, and it never leaves the device.
            let (poster, has_poster) =
                crate::game_icons::resolve_poster(ctx, &g.game_id, &game_id, &g.game_name)
                    .map_or((slint::Image::default(), false), |img| (img, true));
            FeedCardData {
                id: format!(
                    "live-{}",
                    if g.game_id.is_empty() {
                        &g.game_name
                    } else {
                        &g.game_id
                    }
                )
                .into(),
                card_type: "live-session".into(),
                game_name: g.game_name.as_str().into(),
                game_id: game_id.as_str().into(),
                game_icon,
                game_has_icon,
                game_capsule,
                game_has_capsule,
                game_monogram: crate::recent_games::monogram(&g.game_name).into(),
                game_hue_index: crate::recent_games::hue_index(&game_id, &g.game_name),
                live: crate::LiveSessionData {
                    since_min: min as i32,
                    since_text: crate::live_session::since_text(
                        &ctx.app.global::<crate::Tr>(),
                        min,
                    )
                    .into(),
                    names_line: names_line(&ctx.app.global::<crate::Tr>(), &names).into(),
                    member_names: Rc::new(VecModel::from(
                        names
                            .iter()
                            .map(|n| slint::SharedString::from(n.as_str()))
                            .collect::<Vec<_>>(),
                    ))
                    .into(),
                    more_players: people.len().saturating_sub(LIVE_OCTAGONS) as i32,
                    players: Rc::new(VecModel::from(shown)).into(),
                    poster,
                    has_poster,
                },
                ..Default::default()
            }
        })
        .collect()
}

/// What a live card shows, for telling a card that changed from one that did
/// not. A model reset costs a rebuild of every slot.
fn live_signature(cards: &[FeedCardData]) -> Vec<String> {
    cards
        .iter()
        .map(|c| {
            format!(
                "{}|{}|{}|{}|{}|{}",
                c.id,
                c.live.since_text,
                c.live.names_line,
                c.live.players.iter().filter(|p| p.has_avatar).count(),
                c.game_has_capsule || c.game_has_icon,
                c.live.has_poster,
            )
        })
        .collect()
}

/// Put the live session cards on screen again from the presence state. Call
/// after anything that changes who plays what, the roster or an avatar. Does
/// nothing when the live cards did not change.
pub(super) fn refresh_live_session_cards(ctx: &AppContext) {
    let shown: Vec<FeedCardData> = ctx
        .app
        .get_feed_zones()
        .sessions
        .iter()
        .filter(|c| c.card_type == "live-session")
        .collect();
    if live_signature(&shown) == live_signature(&live_session_cards(ctx)) {
        return;
    }
    super::zones::refresh(ctx);
}

/// A game session without a match record: the feed draws it as the played
/// card (header art under the washes), not as the card with the record.
fn is_played_card(backend_type: &str, data: &serde_json::Value) -> bool {
    let n = |k: &str| data.get(k).and_then(|v| v.as_i64()).unwrap_or(0);
    backend_type == "game_session" && n("wins") + n("losses") + n("draws") == 0
}

/// The art slot that the game frame of a card draws. The recap cards draw a
/// header frame (460:215); every other card draws a square, the icon slot.
fn card_art_slot(card_type: &str) -> mello_core::art::ArtSlot {
    match card_type {
        "recap" | "daily-recap" => mello_core::art::ArtSlot::Header,
        _ => mello_core::art::ArtSlot::Icon,
    }
}

/// Look for art again on every card, tile and recap row, and on the NOW
/// PLAYING pill. Runs when the art Worker delivered an image.
pub(super) fn refresh_game_art(ctx: &AppContext) {
    super::stats::refresh_art(ctx);
    // The zones resolve the art of every card when they are built.
    super::zones::refresh(ctx);
    if ctx.app.get_game_active()
        && !ctx.app.get_game_has_runtime_icon()
        && !ctx.app.get_game_has_capsule()
    {
        let (id, name) = (ctx.app.get_game_id(), ctx.app.get_game_name());
        crate::game_icons::push_bar_art(ctx, id.as_str(), name.as_str());
    }
}

type MvpSlot = (String, String, String, String); // (name, initials, stat, user_id)

fn extract_mvps(
    tr: &crate::Tr<'_>,
    data: &serde_json::Value,
    backend_type: &str,
) -> (i32, MvpSlot, MvpSlot, MvpSlot) {
    let empty = || {
        (
            "".to_string(),
            "".to_string(),
            "".to_string(),
            "".to_string(),
        )
    };
    if backend_type != "weekly_recap" {
        return (0, empty(), empty(), empty());
    }
    let members = match data.get("top_members").and_then(|v| v.as_array()) {
        Some(arr) => arr,
        None => return (0, empty(), empty(), empty()),
    };
    let to_slot = |v: &serde_json::Value| -> MvpSlot {
        let name = v
            .get("display_name")
            .and_then(|n| n.as_str())
            .unwrap_or("")
            .to_string();
        let initials = make_initials(&name);
        let user_id = v
            .get("user_id")
            .and_then(|n| n.as_str())
            .unwrap_or("")
            .to_string();
        let mins = v.get("hangout_min").and_then(|n| n.as_i64()).unwrap_or(0);
        let stat = crate::l10n_format::duration_hours_decimal_short(tr, mins as f64);
        (name, initials, stat, user_id)
    };
    let count = members.len().min(3) as i32;
    let s0 = members.first().map(to_slot).unwrap_or_else(empty);
    let s1 = members.get(1).map(to_slot).unwrap_or_else(empty);
    let s2 = members.get(2).map(to_slot).unwrap_or_else(empty);
    (count, s0, s1, s2)
}

/// Resolve a real avatar image from the cache by user id (spec 19). Falls back
/// to (default image, false) so callers render the initials dot instead.
fn resolve_avatar(ctx: &AppContext, user_id: &str) -> (slint::Image, bool) {
    if user_id.is_empty() {
        return (slint::Image::default(), false);
    }
    match ctx.avatar_cache.borrow().get(user_id) {
        Some(img) => (img.clone(), true),
        None => (slint::Image::default(), false),
    }
}

/// Build the recap "this week in games" leaderboard rows from `game_records`.
fn extract_recap_leaderboard(ctx: &AppContext, data: &serde_json::Value) -> Vec<RecapLbRow> {
    let tr = ctx.app.global::<crate::Tr>();
    let arr = match data.get("game_records").and_then(|v| v.as_array()) {
        Some(a) => a,
        None => return Vec::new(),
    };
    arr.iter()
        .take(5)
        .enumerate()
        .map(|(i, v)| {
            let name = v
                .get("display_name")
                .and_then(|n| n.as_str())
                .unwrap_or("")
                .to_string();
            let user_id = v.get("user_id").and_then(|n| n.as_str()).unwrap_or("");
            let wins = v.get("wins").and_then(|n| n.as_i64()).unwrap_or(0);
            let losses = v.get("losses").and_then(|n| n.as_i64()).unwrap_or(0);
            let (avatar, has_avatar) = resolve_avatar(ctx, user_id);
            RecapLbRow {
                user_id: user_id.into(),
                initials: make_initials(&name).into(),
                name: name.into(),
                record: tr.invoke_record_w_l(wins as i32, losses as i32),
                color_index: (i % 5) as i32,
                avatar,
                has_avatar,
            }
        })
        .collect()
}

/// Rows of the Belts moved section: one for each title that changed hands in
/// the recap week, from `belts_moved`. Names come from the recap, so a member
/// who left the crew still has one.
fn extract_recap_belts_moved(
    ctx: &AppContext,
    data: &serde_json::Value,
    seal: &Seal,
) -> Vec<RecapBeltMovedRow> {
    let tr = ctx.app.global::<crate::Tr>();
    let arr = match data.get("belts_moved").and_then(|v| v.as_array()) {
        Some(a) => a,
        None => return Vec::new(),
    };
    let str_of = |v: &serde_json::Value, k: &str| -> String {
        v.get(k).and_then(|n| n.as_str()).unwrap_or("").to_string()
    };
    arr.iter()
        .map(|v| {
            let title_id = str_of(v, "title_id");
            let (title, icon) = head2head::belt_look(&tr, &title_id);
            let (value, unit) = head2head::value_text(
                &tr,
                v.get("value").unwrap_or(&serde_json::Value::Null),
                &str_of(v, "unit"),
            );
            let holder_id = str_of(v, "holder_user_id");
            let holder_name = str_of(v, "holder_name");
            let prev_id = str_of(v, "previous_holder_user_id");
            let prev_name = str_of(v, "previous_holder_name");
            let (holder_avatar, holder_has_avatar) = resolve_avatar(ctx, &holder_id);
            let (prev_avatar, prev_has_avatar) = resolve_avatar(ctx, &prev_id);
            let belt = {
                let cache = ctx.avatar_cache.borrow();
                let moved_ms = v.get("moved_at_ms").and_then(|n| n.as_i64()).unwrap_or(0);
                let value = v.get("value").unwrap_or(&serde_json::Value::Null);
                sealed::reveal_of(
                    &tr,
                    &sealed::Move {
                        title_id: &title_id,
                        moved_ms,
                        holder: &Person::new(&holder_id, &holder_name),
                        prev: &Person::new(&prev_id, &prev_name),
                        value,
                        unit: &str_of(v, "unit"),
                    },
                    &|id| cache.get(id).cloned(),
                    seal,
                )
            };
            RecapBeltMovedRow {
                belt,
                title: title.into(),
                title_upper: head2head::any_title_name_upper(&tr, &title_id).into(),
                stat_line: sealed::stat_line(&tr, &title_id),
                icon,
                value: value.into(),
                unit: unit.into(),
                prev_id: prev_id.as_str().into(),
                holder_id: holder_id.as_str().into(),
                prev_initials: if prev_name.is_empty() {
                    "".into()
                } else {
                    make_initials(&prev_name).into()
                },
                prev_name: prev_name.into(),
                prev_hue: avatar_color_index(&prev_id),
                prev_avatar,
                prev_has_avatar,
                holder_initials: make_initials(&holder_name).into(),
                holder_name: holder_name.into(),
                holder_hue: avatar_color_index(&holder_id),
                holder_avatar,
                holder_has_avatar,
            }
        })
        .collect()
}

/// Rows of the Belts held section: members in count order, from
/// `leaderboard` (the same entries as `belts_held`). A member with no titles
/// has no row.
fn extract_recap_belts_held(ctx: &AppContext, data: &serde_json::Value) -> Vec<RecapBeltHeldRow> {
    let tr = ctx.app.global::<crate::Tr>();
    let arr = match data
        .get("leaderboard")
        .or_else(|| data.get("belts_held"))
        .and_then(|v| v.as_array())
    {
        Some(a) => a,
        None => return Vec::new(),
    };
    let mut rows: Vec<RecapBeltHeldRow> = arr
        .iter()
        .filter_map(|v| {
            let count = v.get("count").and_then(|n| n.as_i64()).unwrap_or(0);
            if count <= 0 {
                return None;
            }
            let user_id = v.get("user_id").and_then(|n| n.as_str()).unwrap_or("");
            let name = v
                .get("display_name")
                .and_then(|n| n.as_str())
                .unwrap_or("")
                .to_string();
            let (avatar, has_avatar) = resolve_avatar(ctx, user_id);
            let titles: Vec<RecapHeldTitle> = v
                .get("title_ids")
                .and_then(|t| t.as_array())
                .map(|ids| {
                    ids.iter()
                        .filter_map(|i| i.as_str())
                        .map(|id| {
                            let (title, icon) = head2head::belt_look(&tr, id);
                            RecapHeldTitle {
                                title: title.into(),
                                icon,
                            }
                        })
                        .collect()
                })
                .unwrap_or_default();
            Some((
                count,
                RecapBeltHeldRow {
                    rank: 0,
                    user_id: user_id.into(),
                    initials: make_initials(&name).into(),
                    name: name.into(),
                    hue: avatar_color_index(user_id),
                    avatar,
                    has_avatar,
                    count: count as i32,
                    titles: ModelRc::new(VecModel::from(titles)),
                },
            ))
        })
        .map(|(_, r)| r)
        .collect();
    // The backend sends them most first. Keep that order for equal counts.
    rows.sort_by_key(|r| std::cmp::Reverse(r.count));
    // The same count is the same rank (1, 2, 3, 4, 4, 4).
    let counts: Vec<i32> = rows.iter().map(|r| r.count).collect();
    for r in rows.iter_mut() {
        r.rank = 1 + counts.iter().filter(|&&c| c > r.count).count() as i32;
    }
    rows
}

/// The game awards of a recap. An award with a `value` gets its title and its
/// detail from `Tr` by its kind. A recap stored before `value` keeps its
/// English title and detail.
fn extract_recap_awards(tr: &crate::Tr<'_>, data: &serde_json::Value) -> Vec<RecapAwardRow> {
    let arr = match data.get("awards").and_then(|v| v.as_array()) {
        Some(a) => a,
        None => return Vec::new(),
    };
    arr.iter()
        // Belt awards are drawn as the Belts moved section, with the two members.
        .filter(|v| v.get("kind").and_then(|k| k.as_str()) != Some("belt"))
        .map(|v| {
            let s = |k: &str| -> slint::SharedString {
                v.get(k).and_then(|n| n.as_str()).unwrap_or("").into()
            };
            let kind = s("kind");
            let value = v
                .get("value")
                .and_then(|n| n.as_i64())
                .filter(|&n| n > 0)
                .map(|n| n.min(i64::from(i32::MAX)) as i32);
            let (title, detail) = match value.and_then(|n| award_text(tr, kind.as_str(), n)) {
                Some(text) => text,
                None => (s("title"), s("detail")),
            };
            RecapAwardRow {
                kind,
                title,
                name: s("name"),
                detail,
            }
        })
        .collect()
}

/// The title and the detail of a game award: `n` is the matches (grinder),
/// the wins in a row (heater) or the losses in a row (skid). `None` for
/// another kind.
fn award_text(
    tr: &crate::Tr<'_>,
    kind: &str,
    n: i32,
) -> Option<(slint::SharedString, slint::SharedString)> {
    match kind {
        "grinder" => Some((tr.get_award_grinder(), tr.invoke_matches(n))),
        "heater" => Some((tr.get_award_heater(), tr.invoke_feed_win_streak(n))),
        "skid" => Some((tr.get_award_skid(), tr.invoke_feed_loss_skid(n))),
        _ => None,
    }
}

/// A member of a recap with the avatar the client holds. `count` is minutes or
/// clips, by the caller.
fn recap_person(ctx: &AppContext, user_id: &str, name: &str, count: i64) -> RecapPerson {
    let (avatar, has_avatar) = resolve_avatar(ctx, user_id);
    RecapPerson {
        name: name.into(),
        user_id: user_id.into(),
        initials: make_initials(name).into(),
        hue: avatar_color_index(if user_id.is_empty() { name } else { user_id }),
        avatar,
        has_avatar,
        count: count.clamp(0, i64::from(i32::MAX)) as i32,
    }
}

/// The most active member of a weekly recap, with the minutes. The default
/// (no name) when the recap has none.
fn extract_recap_active(ctx: &AppContext, data: &serde_json::Value) -> RecapPerson {
    let Some(top) = data
        .get("top_members")
        .and_then(|v| v.as_array())
        .and_then(|a| a.first())
    else {
        return RecapPerson::default();
    };
    let name = top
        .get("display_name")
        .and_then(|v| v.as_str())
        .unwrap_or("");
    if name.is_empty() {
        return RecapPerson::default();
    }
    let id = top.get("user_id").and_then(|v| v.as_str()).unwrap_or("");
    let min = top.get("hangout_min").and_then(|v| v.as_i64()).unwrap_or(0);
    recap_person(ctx, id, name, min)
}

/// The member with the most clips of the week, with the count. The default when
/// nobody clipped.
fn extract_recap_clipped(ctx: &AppContext, data: &serde_json::Value) -> RecapPerson {
    let name = data
        .get("most_clipped")
        .and_then(|v| v.as_str())
        .unwrap_or("");
    let count = data
        .get("most_clipped_count")
        .and_then(|v| v.as_i64())
        .unwrap_or(0);
    // A recap stored before the count existed names the member and no more.
    if name.is_empty() || count <= 0 {
        return RecapPerson::default();
    }
    let id = data
        .get("most_clipped_user_id")
        .and_then(|v| v.as_str())
        .unwrap_or("");
    recap_person(ctx, id, name, count)
}

/// Every game of the recap week with its minutes, most first, and the total.
/// A game with no minutes (a recap stored before `minutes`) is left out.
fn extract_recap_games(ctx: &AppContext, data: &serde_json::Value) -> (Vec<RecapGameRow>, i32) {
    let Some(arr) = data.get("games_played").and_then(|v| v.as_array()) else {
        return (Vec::new(), 0);
    };
    let mut rows: Vec<RecapGameRow> = arr
        .iter()
        .filter_map(|v| {
            let name = v.get("game").and_then(|g| g.as_str())?.to_string();
            let minutes = v.get("minutes").and_then(|m| m.as_i64()).unwrap_or(0);
            if name.is_empty() || minutes <= 0 {
                return None;
            }
            let (game_id, _, _) = resolve_game_meta(ctx, "", &name);
            let art = crate::game_icons::resolve_tile_art_slot(
                ctx,
                "",
                &game_id,
                &name,
                mello_core::art::ArtSlot::Header,
            );
            Some(RecapGameRow {
                monogram: crate::recent_games::monogram(&name).into(),
                hue_index: crate::recent_games::hue_index(&game_id, &name),
                game_id: game_id.into(),
                name: name.into(),
                icon: art.icon,
                has_icon: art.has_icon,
                capsule: art.capsule,
                has_capsule: art.has_capsule,
                minutes: minutes.clamp(0, i64::from(i32::MAX)) as i32,
            })
        })
        .collect();
    rows.sort_by_key(|r| std::cmp::Reverse(r.minutes));
    let total = rows.iter().map(|r| r.minutes).sum();
    (rows, total)
}

/// The clip of the week: the longest clip, which the clip player can play. The
/// default (no path) when the week had no clip or the clip has no media.
fn extract_recap_clip(ctx: &AppContext, data: &serde_json::Value) -> RecapClip {
    let Some(c) = data.get("clip_of_week").filter(|v| v.is_object()) else {
        return RecapClip::default();
    };
    let str_of = |k: &str| c.get(k).and_then(|v| v.as_str()).unwrap_or("").to_string();
    let clip_path = c
        .get("media_url")
        .and_then(|v| v.as_str())
        .filter(|s| !s.is_empty())
        .unwrap_or("")
        .to_string();
    let secs = c
        .get("duration_seconds")
        .and_then(|v| v.as_f64())
        .unwrap_or(0.0);
    let whole = secs.round().max(0.0) as u32;
    let names: Vec<String> = c
        .get("participant_names")
        .and_then(|v| v.as_array())
        .map(|a| {
            a.iter()
                .filter_map(|n| n.as_str().map(String::from))
                .collect()
        })
        .unwrap_or_default();
    let people: Vec<RecapPerson> = names
        .iter()
        .take(4)
        .map(|n| recap_person(ctx, "", n, 0))
        .collect();
    let when = c
        .get("ts")
        .and_then(|v| v.as_i64())
        .filter(|&t| t > 0)
        .map(|t| {
            crate::l10n_format::weekday_name(
                &ctx.app.global::<crate::Tr>(),
                crate::l10n_format::civil_day(t).weekday,
            )
        })
        .unwrap_or_default();
    let waveform = c
        .get("waveform")
        .and_then(|v| v.as_str())
        .map(decode_clip_waveform)
        .unwrap_or_default();
    RecapClip {
        clip_path: clip_path.into(),
        title: str_of("title").into(),
        duration: crate::l10n_format::duration_clock(&ctx.app.global::<crate::Tr>(), whole as i64)
            .into(),
        duration_ms: (secs * 1000.0).round() as i32,
        game_name: str_of("game").into(),
        when: when.into(),
        waveform: ModelRc::new(VecModel::from(waveform)),
        people: ModelRc::new(VecModel::from(people)),
        names: crate::l10n_format::list_and(&ctx.app.global::<crate::Tr>(), &names).into(),
    }
}

/// Compact "this week in games" summary, e.g. "312 matches · CS2, Rocket League".
fn games_summary(tr: &crate::Tr<'_>, data: &serde_json::Value) -> String {
    let arr = match data.get("games_played").and_then(|v| v.as_array()) {
        Some(a) => a,
        None => return String::new(),
    };
    let total: i64 = arr
        .iter()
        .filter_map(|v| v.get("matches").and_then(|m| m.as_i64()))
        .sum();
    if total == 0 {
        return String::new();
    }
    let games: Vec<String> = arr
        .iter()
        .take(3)
        .filter_map(|v| v.get("game").and_then(|g| g.as_str()).map(String::from))
        .collect();
    let total = total.clamp(0, i64::from(i32::MAX)) as i32;
    if games.is_empty() {
        tr.invoke_matches(total).into()
    } else {
        tr.invoke_matches_in_games(total, crate::l10n_format::list_comma(tr, &games).into())
            .into()
    }
}

/// Humanized session length for the redesigned cards: "3m", "47m", "9h 7m".
/// Sub-minute sessions round up to "1m" — "0:45" style strings read as
/// ambiguous clock times (the exact complaint about the old card).
fn humanize_duration(tr: &crate::Tr<'_>, duration_secs: f64) -> String {
    if duration_secs <= 0.0 {
        return String::new();
    }
    let mins = ((duration_secs / 60.0).ceil() as u64).max(1);
    humanize_duration_min(tr, mins as i64)
}

fn humanize_duration_min(tr: &crate::Tr<'_>, mins: i64) -> String {
    if mins <= 0 {
        return String::new();
    }
    crate::l10n_format::duration_hm_short(tr, mins)
}

/// Tiles for the recent games card, keyed by game id, from the server's
/// `games` array.
///
/// Each tile carries its owners (`member_ids` of the server) as octagons, the
/// poster grid's pips. With two or more PCs the row is capped at five tiles,
/// sorted by last played as the server sends them.
///
/// Art ladder: the runtime icon (cached or crew-shared), else the Steam header
/// art on this disk, else the monogram. Nothing leaves the device. The log
/// carries counts only.
pub(super) fn extract_recent_game_tiles(
    ctx: &AppContext,
    data: &serde_json::Value,
) -> Vec<RecentGameTile> {
    let tr = ctx.app.global::<crate::Tr>();
    let installed = ctx.installed_games.borrow();
    let installed_ids: std::collections::HashSet<String> =
        installed.iter().map(|g| g.game_id.clone()).collect();
    let installed_names: std::collections::HashSet<String> = installed
        .iter()
        .map(|g| g.name.trim().to_lowercase())
        .collect();
    drop(installed);

    let rows = data
        .get("games")
        .and_then(|v| v.as_array())
        .cloned()
        .unwrap_or_default();
    let (viewer, members) = h2h_roster(ctx);
    let person_of = |id: &str| -> Option<Person> {
        if id == viewer.id {
            Some(viewer.clone())
        } else {
            members.iter().find(|m| m.id == id).cloned()
        }
    };
    let owner_ids: Vec<Vec<String>> = rows
        .iter()
        .map(|row| {
            row.get("member_ids")
                .and_then(|v| v.as_array())
                .map(|a| {
                    a.iter()
                        .filter_map(|v| v.as_str().map(str::to_string))
                        .collect()
                })
                .unwrap_or_default()
        })
        .collect();
    let pc_count =
        crate::recent_games::pc_count_of(data.get("pc_count").and_then(|v| v.as_i64()), &owner_ids);
    let (mut local_art, mut tracked_count, mut installed_count) = (0, 0, 0);
    let mut tiles: Vec<RecentGameTile> = rows
        .iter()
        .zip(owner_ids.iter())
        .filter_map(|(row, owner_ids)| {
            let game_name = row.get("game_name")?.as_str()?;
            let wire_id = row.get("game_id").and_then(|v| v.as_str()).unwrap_or("");
            let minutes = row.get("minutes").and_then(|v| v.as_i64()).unwrap_or(0);
            let wire_launcher = row.get("launcher").and_then(|v| v.as_str()).unwrap_or("");
            let (game_id, _, _) = resolve_game_meta(ctx, wire_id, game_name);

            // One art form per frame shape. The list row is a 48 px square
            // (icon slot). The poster grid is a header frame (header slot),
            // asked for only when the card can be a grid.
            let square = crate::game_icons::resolve_tile_art_slot(
                ctx,
                wire_id,
                &game_id,
                game_name,
                mello_core::art::ArtSlot::Icon,
            );
            let (game_icon, has_icon) = (square.icon, square.has_icon);
            let (capsule, has_capsule) = if crate::recent_games::is_grid(pc_count) {
                let art = crate::game_icons::resolve_tile_art(ctx, wire_id, &game_id, game_name);
                (art.capsule, art.has_capsule)
            } else {
                (slint::Image::default(), false)
            };
            if has_capsule || has_icon {
                local_art += 1;
            }
            let tracked = mello_core::game_sensing::is_tracked_game(wire_id, game_name)
                || mello_core::game_sensing::is_tracked_game(&game_id, game_name);
            if tracked {
                tracked_count += 1;
            }
            if crate::recent_games::is_installed(
                wire_id,
                game_name,
                &installed_ids,
                &installed_names,
            ) || crate::recent_games::is_installed(
                &game_id,
                "",
                &installed_ids,
                &installed_names,
            ) {
                installed_count += 1;
            }
            let launcher = crate::recent_games::launcher_of(wire_id, wire_launcher);
            Some(RecentGameTile {
                game_id: game_id.as_str().into(),
                game_name: game_name.into(),
                monogram: crate::recent_games::monogram(game_name).into(),
                hue_index: crate::recent_games::hue_index(&game_id, game_name),
                game_icon,
                has_icon,
                capsule,
                has_capsule,
                hours: crate::recent_games::hours_label(&tr, minutes, &launcher).into(),
                // The caption comes with the week's line, from three PCs.
                when: if pc_count >= 3 {
                    crate::recent_games::when_label(
                        &tr,
                        row.get("last_played").and_then(|v| v.as_i64()).unwrap_or(0),
                        crate::converters::current_time_ms(),
                    )
                } else {
                    String::new()
                }
                .into(),
                caption: crate::recent_games::caption_label(
                    &tr,
                    &crate::recent_games::when_label(
                        &tr,
                        row.get("last_played").and_then(|v| v.as_i64()).unwrap_or(0),
                        crate::converters::current_time_ms(),
                    ),
                    minutes,
                    &launcher,
                )
                .into(),
                tracked,
                owners: Rc::new(VecModel::from(
                    owner_ids
                        .iter()
                        .filter_map(|id| person_of(id))
                        .map(|p| live_person(ctx, &p))
                        .collect::<Vec<_>>(),
                ))
                .into(),
            })
        })
        .collect();
    if crate::recent_games::is_grid(pc_count) {
        tiles.truncate(crate::recent_games::GRID_TILES);
    }
    log::info!(
        "[installed] {} tile(s), {} with local art, {} tracked, {} installed",
        tiles.len(),
        local_art,
        tracked_count,
        installed_count
    );
    tiles
}

/// The minutes a game session card shows, and if they are the active time.
/// The card uses the active time when the wall time is inflated (the game
/// ran overnight). GAME-SURFACING §4.
fn game_session_display_min(duration_min: i64, active_min: i64) -> (i64, bool) {
    let use_active = active_min > 0 && active_min * 3 < duration_min;
    if use_active {
        (active_min, true)
    } else {
        (duration_min, false)
    }
}

/// Wall-time duration for game sessions; uses active time when wall time is
/// inflated (left running overnight). GAME-SURFACING §4.
fn game_session_duration_display(tr: &crate::Tr<'_>, duration_min: i64, active_min: i64) -> String {
    let (display_min, use_active) = game_session_display_min(duration_min, active_min);
    let body = humanize_duration_min(tr, display_min);
    if body.is_empty() {
        return body;
    }
    if use_active {
        crate::l10n_format::approx(tr, &body)
    } else {
        body
    }
}

/// The duration of a game session as the parts of a `StatValue`: the value,
/// the unit and the tail. "2" "m" for 2 minutes; "2" "h" "05" for 125
/// minutes; "1" "h" "" for a full hour. "~" leads the value of an active
/// time. All empty for no duration.
fn game_session_duration_stat(
    tr: &crate::Tr<'_>,
    duration_min: i64,
    active_min: i64,
) -> (String, String, String) {
    let (min, approx) = game_session_display_min(duration_min, active_min);
    if min <= 0 {
        return (String::new(), String::new(), String::new());
    }
    let value = |n: i64| {
        if approx {
            crate::l10n_format::approx(tr, &n.to_string())
        } else {
            n.to_string()
        }
    };
    if min < 60 {
        (
            value(min),
            tr.get_unit_minutes_short().into(),
            String::new(),
        )
    } else {
        let tail = match min % 60 {
            0 => String::new(),
            m => format!("{m:02}"),
        };
        (value(min / 60), tr.get_unit_hours().into(), tail)
    }
}

/// Resolve `(game_id, short_name, color_hex)` for a card: the bundled DB by
/// id, then by display name (stream sessions and legacy events carry only a
/// name), then the user's confirmed custom games. Unresolved names keep an
/// empty id/short-name so the badge falls back to the raw name.
fn resolve_game_meta(
    _ctx: &AppContext,
    game_id: &str,
    game_name: &str,
) -> (String, String, Option<String>) {
    thread_local! {
        static CATALOGUE: std::cell::OnceCell<Option<mello_core::catalogue::Head>> =
            const { std::cell::OnceCell::new() };
    }
    let catalogued = CATALOGUE.with(|head| {
        let head = head.get_or_init(mello_core::catalogue::Head::bundled);
        let head = head.as_ref()?;
        let entry = if !game_id.is_empty() {
            head.by_game_id(game_id)
        } else {
            None
        }
        .or_else(|| {
            // Stream sessions and pre-`game_id` events carry only a name.
            (!game_name.is_empty())
                .then(|| head.by_name(game_name))
                .flatten()
        })?;
        Some((
            entry.game_id.to_string(),
            entry.short_name.to_string(),
            None,
        ))
    });
    if let Some(resolved) = catalogued {
        return resolved;
    }

    // Everything the catalogue has never heard of — a game discovered in an
    // installed library, or one nothing could name — still needs a badge.
    // Deriving from the display name is what stops those cards rendering a
    // blank square, which is what happened while this fell back to "".
    let short = if game_name.is_empty() {
        String::new()
    } else {
        mello_core::library::derive_short_name(game_name)
    };
    (game_id.to_string(), short, None)
}

/// The card fields of a game clip (CLIPS.md 15.6). The clipper's
/// PC has the files: it shows its poster and plays its clip at once. The
/// crew shows the poster when it is up, and plays when the video is up.
#[derive(Debug, Default, PartialEq)]
struct GameClipFields {
    play_path: String,
    poster_url: String,
    local_poster: String,
    uploading: bool,
    can_play: bool,
}

/// `viewer_id` is the user who sees the card. Only the clipper plays the
/// local file: two accounts on one PC must not share it.
fn game_clip_fields(
    data: &serde_json::Value,
    viewer_id: &str,
    exists: impl Fn(&str) -> bool,
) -> Option<GameClipFields> {
    if data.get("clip_type").and_then(|v| v.as_str()) != Some("game") {
        return None;
    }
    let field = |key: &str| {
        data.get(key)
            .and_then(|v| v.as_str())
            .filter(|s| !s.is_empty())
            .map(String::from)
    };
    let media_url = field("media_url");
    let clipper = field("actor_id").is_some_and(|id| id == viewer_id);
    let local = field("local_path").filter(|p| clipper && exists(p));
    let local_poster = local
        .as_deref()
        .map(|p| {
            std::path::Path::new(p)
                .with_extension("jpg")
                .to_string_lossy()
                .into_owned()
        })
        .filter(|p| exists(p))
        .unwrap_or_default();
    let play_path = local.or_else(|| media_url.clone()).unwrap_or_default();
    Some(GameClipFields {
        can_play: !play_path.is_empty(),
        uploading: media_url.is_none(),
        play_path,
        poster_url: field("poster_url").unwrap_or_default(),
        local_poster,
    })
}

/// The first clip card of the zones that `pick` takes.
pub(crate) fn clip_card(
    app: &MainWindow,
    pick: impl Fn(&FeedCardData) -> bool,
) -> Option<FeedCardData> {
    super::zones::cards(&app.get_feed_zones())
        .into_iter()
        .map(|(_, c)| c)
        .find(|c| c.card_type.as_str() == "clip" && pick(c))
}

/// The game clip card of the zones that plays `path`.
pub(crate) fn game_clip_card(app: &MainWindow, path: &str) -> Option<FeedCardData> {
    if path.is_empty() {
        return None;
    }
    super::zones::cards(&app.get_feed_zones())
        .into_iter()
        .map(|(_, c)| c)
        .find(|c| {
            c.card_type.as_str() == "clip"
                && c.clip_kind.as_str() == "game"
                && c.clip_path.as_str() == path
        })
}

/// What a game clip card holds of the link outside the crew (CLIPS.md 16).
#[derive(Default)]
struct ClipShareFields {
    id: String,
    meta: String,
    link: String,
    shared_by_name: String,
    shared_date: String,
    view: crate::clip_share::ShareView,
    people: Vec<crate::ClipSharePerson>,
    people_more: i32,
}

fn clip_share_fields(
    ctx: &AppContext,
    tr: &crate::Tr<'_>,
    data: &serde_json::Value,
    game: &str,
    ts: i64,
) -> ClipShareFields {
    let text = |key: &str| {
        data.get(key)
            .and_then(|v| v.as_str())
            .unwrap_or("")
            .to_string()
    };
    let day = |ms: i64| {
        if ms > 0 {
            crate::l10n_format::day_month_short(tr, crate::l10n_format::civil_day(ms))
        } else {
            String::new()
        }
    };
    let view = crate::clip_share::share_view(
        data,
        ctx.app.get_user_id().as_str(),
        crate::clip_share::viewer_role(ctx),
    );
    let (people, people_more) = crate::clip_share::people(ctx, data);
    let clip_day = day(ts);
    ClipShareFields {
        id: text("clip_id"),
        meta: match (game.is_empty(), clip_day.is_empty()) {
            (false, false) => crate::l10n_format::dot_pair(tr, game, &clip_day),
            (false, true) => game.to_string(),
            _ => clip_day,
        },
        link: if view.state == 1 {
            crate::clip_share::link_text(&text("share_id"))
        } else {
            String::new()
        },
        shared_by_name: text("shared_by_name"),
        shared_date: day(data.get("shared_at").and_then(|v| v.as_i64()).unwrap_or(0)),
        view,
        people,
        people_more,
    }
}

// Build a feed card from a server feed entry. card_type is the server-provided
// feed type; the backend type is recovered for copy extraction.
pub(super) fn build_feed_card(
    ctx: &AppContext,
    id: &str,
    feed_type: &str,
    raw_data: &serde_json::Value,
    ts: i64,
) -> FeedCardData {
    let data = normalized_entry_data(raw_data);
    let tr = ctx.app.global::<crate::Tr>();
    let backend_type = derive_backend_type(feed_type, &data);

    let snapshot_urls: Vec<String> = data
        .get("snapshot_urls")
        .and_then(|v| v.as_array())
        .map(|a| {
            a.iter()
                .filter_map(|v| v.as_str().map(|s| s.to_string()))
                .collect()
        })
        .unwrap_or_default();
    let has_snapshots = !snapshot_urls.is_empty();

    let actor = extract_actor(&tr, &data, backend_type);
    let title = extract_title(&tr, &data, backend_type, &actor);
    let subtitle = extract_subtitle(&tr, &data, backend_type);

    let duration_secs = data
        .get("duration_seconds")
        .and_then(|v| v.as_f64())
        .or_else(|| {
            data.get("duration_min")
                .and_then(|v| v.as_f64())
                .map(|m| m * 60.0)
        })
        .or_else(|| {
            data.get("longest_session_min")
                .and_then(|v| v.as_f64())
                .map(|m| m * 60.0)
        })
        .unwrap_or(0.0);

    let duration_min = data
        .get("duration_min")
        .and_then(|v| v.as_i64())
        .unwrap_or(0) as i32;

    let duration_str = if duration_secs >= 3600.0 {
        let h = (duration_secs / 3600.0) as i32;
        let m = ((duration_secs % 3600.0) / 60.0) as i32;
        tr.invoke_duration_h_m_short(h, m).into()
    } else if duration_secs > 0.0 {
        crate::l10n_format::duration_clock(&tr, duration_secs as i64)
    } else {
        String::new()
    };

    let game = data
        .get("game")
        .or_else(|| data.get("game_name"))
        .or_else(|| data.get("top_game"))
        .or_else(|| data.get("title"))
        .and_then(|v| v.as_str())
        .unwrap_or("")
        .to_string();

    // Stable id for the game icon; empty on legacy events and stream
    // sessions, where it is recovered from the game name below.
    let game_id = data
        .get("game_id")
        .and_then(|v| v.as_str())
        .unwrap_or("")
        .to_string();
    let wire_game_id = game_id.clone();
    let (game_id, game_short_name, game_color_hex) = resolve_game_meta(ctx, &game_id, &game);
    let game_has_color = game_color_hex.is_some();
    let game_color = slint::Color::from_argb_encoded(super::game::parse_hex_color(
        game_color_hex.as_deref().unwrap_or("#2a2a30"),
    ));
    // Runtime icon (exe-extracted / crew-shared) for games without bundled
    // art; a cache miss requests the crew copy once per run.
    // One art form per frame shape: the recap cards draw a header frame, every
    // other card a square (icon slot). A game session without a match record
    // is the played card: the header art fills it. The ids are the ones the
    // live card uses, so both find the same art.
    let played_card = is_played_card(backend_type, &data);
    let art_slot = if played_card {
        mello_core::art::ArtSlot::Header
    } else {
        card_art_slot(feed_type)
    };
    let art =
        crate::game_icons::resolve_tile_art_slot(ctx, &wire_game_id, &game_id, &game, art_slot);
    let (game_icon, game_has_icon) = (art.icon, art.has_icon);
    let (game_capsule, game_has_capsule) = (art.capsule, art.has_capsule);
    let game_monogram = crate::recent_games::monogram(&game);
    let game_hue_index = crate::recent_games::hue_index(&game_id, &game);

    let clip_path = data
        .get("media_url")
        .and_then(|v| v.as_str())
        .filter(|s| !s.is_empty())
        .or_else(|| data.get("local_path").and_then(|v| v.as_str()))
        .unwrap_or("")
        .to_string();
    let game_clip = if feed_type == "clip" {
        game_clip_fields(&data, ctx.app.get_user_id().as_str(), |p| {
            std::path::Path::new(p).exists()
        })
    } else {
        None
    };
    let clip_path = game_clip
        .as_ref()
        .map(|g| g.play_path.clone())
        .unwrap_or(clip_path);
    // A game clip's poster is its one snapshot.
    let snapshot_urls = match &game_clip {
        Some(g) if !g.poster_url.is_empty() => vec![g.poster_url.clone()],
        Some(_) => Vec::new(),
        None => snapshot_urls,
    };
    let game_clip_has_poster = game_clip
        .as_ref()
        .is_some_and(|g| !g.poster_url.is_empty() || !g.local_poster.is_empty());

    let participant_count = data
        .get("participants")
        .or_else(|| data.get("participant_ids"))
        .or_else(|| data.get("player_ids"))
        .and_then(|v| v.as_array())
        .map(|a| a.len() as i32)
        .or_else(|| {
            data.get("peak_count")
                .or_else(|| data.get("peak_viewers"))
                .and_then(|v| v.as_i64())
                .map(|n| n as i32)
        })
        .unwrap_or(0);

    let clip_count = data
        .get("clip_count")
        .and_then(|v| v.as_i64())
        .map(|n| n.max(0) as i32)
        .unwrap_or(0);

    let ts_secs = ts / 1000;
    let now_secs = std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .unwrap_or_default()
        .as_secs() as i64;
    let timestamp = crate::l10n_format::feed_card_age(&tr, now_secs - ts_secs, ts_secs);
    let timestamp_upper = crate::l10n_format::feed_card_age_upper(&tr, now_secs - ts_secs, ts_secs);

    // Rich game-session card fields (spec 19 B2). Retype game sessions so the
    // feed dispatches them to the rich GameSessionCard instead of SessionCard.
    let is_game_session = backend_type == "game_session";
    let card_type = if is_game_session {
        "game-session"
    } else {
        feed_type
    };
    let game_verified = is_game_session
        && data
            .get("verified")
            .and_then(|v| v.as_bool())
            .unwrap_or(false);
    let (
        game_record,
        game_wins,
        game_losses,
        game_draws,
        game_streak_text,
        game_streak_positive,
        game_winrate,
        game_matches,
    ) = if is_game_session {
        let w = data.get("wins").and_then(|v| v.as_i64()).unwrap_or(0);
        let l = data.get("losses").and_then(|v| v.as_i64()).unwrap_or(0);
        let d = data.get("draws").and_then(|v| v.as_i64()).unwrap_or(0);
        let streak = data
            .get("streak_after")
            .and_then(|v| v.as_i64())
            .unwrap_or(0);
        let matches = w + l + d;
        let record: String = if matches > 0 {
            if d > 0 {
                tr.invoke_record_dash_w_l_d(w as i32, l as i32, d as i32)
                    .into()
            } else {
                tr.invoke_record_dash_w_l(w as i32, l as i32).into()
            }
        } else {
            String::new()
        };
        let streak_text: String = if streak > 0 {
            tr.invoke_streak_wins(streak as i32).into()
        } else if streak < 0 {
            tr.invoke_streak_losses((-streak) as i32).into()
        } else {
            "—".to_string()
        };
        let decided = w + l;
        let winrate = if decided > 0 {
            crate::l10n_format::percent(&tr, (w * 100) / decided)
        } else {
            "—".to_string()
        };
        (
            record,
            w as i32,
            l as i32,
            d as i32,
            streak_text,
            streak >= 0,
            winrate,
            matches as i32,
        )
    } else {
        (
            String::new(),
            0,
            0,
            0,
            String::new(),
            true,
            String::new(),
            0,
        )
    };

    // --- Session card redesign (voice/stream): typed, person-aware fields ---
    let session_kind = if feed_type == "session" || feed_type == "session-preview" {
        match backend_type {
            "stream_session" => "stream",
            // The Sessions zone holds voice sessions (CREW-FEED-ZONES.md 6).
            "voice_session" => "voice",
            _ => "",
        }
    } else {
        ""
    };
    let active_min = data.get("active_min").and_then(|v| v.as_i64()).unwrap_or(0);
    let duration_human = if is_game_session {
        game_session_duration_display(&tr, duration_min as i64, active_min)
    } else {
        humanize_duration(&tr, duration_secs)
    };
    let (duration_value, duration_unit, duration_tail) = if is_game_session {
        game_session_duration_stat(&tr, duration_min as i64, active_min)
    } else {
        Default::default()
    };
    let peak_count = data
        .get("peak_viewers")
        .or_else(|| data.get("peak_count"))
        .and_then(|v| v.as_i64())
        .unwrap_or(0) as i32;
    let channel_name = data
        .get("channel_name")
        .and_then(|v| v.as_str())
        .unwrap_or("")
        .to_string();
    // Actor avatar: the streamer for streams, the session owner for game
    // sessions (badged on the icon / leading the footer stack).
    let actor_avatar_id = match backend_type {
        "stream_session" => data.get("streamer_id").and_then(|v| v.as_str()),
        "game_session" => data
            .get("player_ids")
            .and_then(|v| v.as_array())
            .and_then(|a| a.first())
            .and_then(|v| v.as_str()),
        _ => None,
    };
    // The user id of the actor, for the OG crown: the avatar's id, and for a
    // clip the clipper (`actor_id` of the clip event).
    let actor_id = actor_avatar_id
        .or_else(|| match backend_type {
            "clip" => data.get("actor_id").and_then(|v| v.as_str()),
            _ => None,
        })
        .unwrap_or("");
    let (actor_avatar, actor_has_avatar) = match actor_avatar_id {
        Some(id) if !id.is_empty() => resolve_avatar(ctx, id),
        _ => (slint::Image::default(), false),
    };
    // Voice sessions carry participant_*; game sessions carry player_*.
    let participant_names: Vec<String> = data
        .get("participant_names")
        .or_else(|| data.get("player_names"))
        .and_then(|v| v.as_array())
        .map(|a| {
            a.iter()
                .filter_map(|v| v.as_str().map(String::from))
                .collect()
        })
        .unwrap_or_default();
    let participants_line = if participant_names.len() <= 2 {
        crate::l10n_format::list_comma(&tr, &participant_names)
    } else {
        crate::l10n_format::list_plus(&tr, &participant_names[..2], participant_names.len() - 2)
    };
    let participant_ids: Vec<String> = data
        .get("participant_ids")
        .or_else(|| data.get("player_ids"))
        .and_then(|v| v.as_array())
        .map(|a| {
            a.iter()
                .filter_map(|v| v.as_str().map(String::from))
                .collect()
        })
        .unwrap_or_default();
    let part_slot = |i: usize| -> (slint::SharedString, slint::Image, bool) {
        let initials = participant_names
            .get(i)
            .map(|n| make_initials(n))
            .unwrap_or_default();
        let (avatar, has) = participant_ids
            .get(i)
            .map(|id| resolve_avatar(ctx, id))
            .unwrap_or((slint::Image::default(), false));
        (initials.into(), avatar, has)
    };
    // The user ids of the participants, for the OG crown. A clip carries
    // them as `participants`.
    let crown_ids: Vec<&str> = data
        .get("participant_ids")
        .or_else(|| data.get("player_ids"))
        .or_else(|| data.get("participants"))
        .and_then(|v| v.as_array())
        .map(|a| a.iter().filter_map(|v| v.as_str()).collect())
        .unwrap_or_default();
    let part_id =
        |i: usize| -> slint::SharedString { crown_ids.get(i).copied().unwrap_or_default().into() };
    let (part0_initials, part0_avatar, part0_has_avatar) = part_slot(0);
    let (part1_initials, part1_avatar, part1_has_avatar) = part_slot(1);
    let (part2_initials, part2_avatar, part2_has_avatar) = part_slot(2);

    let clip_share = if game_clip.is_some() {
        clip_share_fields(ctx, &tr, &data, &game, ts)
    } else {
        ClipShareFields::default()
    };

    let (mvp_count, mvp0, mvp1, mvp2) = extract_mvps(&tr, &data, backend_type);
    let (mvp0_av, mvp0_has_av) = resolve_avatar(ctx, &mvp0.3);
    let (mvp1_av, mvp1_has_av) = resolve_avatar(ctx, &mvp1.3);
    let (mvp2_av, mvp2_has_av) = resolve_avatar(ctx, &mvp2.3);
    let recap_leaderboard = extract_recap_leaderboard(ctx, &data);
    let recap_awards = extract_recap_awards(&tr, &data);
    let mut recap_belts_moved = with_seal(ctx, |seal| extract_recap_belts_moved(ctx, &data, seal));
    // A daily recap lists two belts at most, the server's newest first.
    if backend_type == "daily_recap" {
        recap_belts_moved.truncate(2);
    }
    let recap_belts_held = extract_recap_belts_held(ctx, &data);
    let recap_games_summary = games_summary(&tr, &data);
    let is_weekly_recap = backend_type == "weekly_recap";
    let recap_active = if is_weekly_recap {
        extract_recap_active(ctx, &data)
    } else {
        Default::default()
    };
    let recap_clipped = if is_weekly_recap {
        extract_recap_clipped(ctx, &data)
    } else {
        Default::default()
    };
    let (recap_games, recap_games_min) = if is_weekly_recap {
        extract_recap_games(ctx, &data)
    } else {
        (Vec::new(), 0)
    };
    let recap_clip = if is_weekly_recap {
        extract_recap_clip(ctx, &data)
    } else {
        Default::default()
    };
    let was_seen = ctx
        .settings
        .borrow()
        .seen_session_ids
        .iter()
        .any(|s| s == id);

    let duration_ms = (duration_secs * 1000.0).round() as i32;
    let waveform = if backend_type == "clip" {
        waveform_from_data(&data)
    } else {
        ModelRc::new(slint::VecModel::from(Vec::<f32>::new()))
    };

    FeedCardData {
        id: id.into(),
        card_type: card_type.into(),
        title: title.into(),
        subtitle: subtitle.into(),
        timestamp: timestamp.into(),
        timestamp_upper: timestamp_upper.into(),
        duration: duration_str.into(),
        duration_min,
        actor_name: actor.clone().into(),
        actor_id: actor_id.into(),
        actor_initials: make_initials(&actor).into(),
        actor_hue_index: avatar_color_index(actor_avatar_id.unwrap_or(&actor)),
        // "Week 4" when the server counts the crew's weeks (`week_number`).
        // An older recap has no number: "Week of 6 Oct" from its start.
        recap_week: if backend_type == "weekly_recap" {
            match data
                .get("week_number")
                .and_then(|v| v.as_i64())
                .filter(|&n| n > 0)
            {
                Some(n) => crate::l10n_format::week_number(&tr, n),
                None => crate::l10n_format::week_of(&tr, recap_week_start_ms(&data)),
            }
        } else {
            String::new()
        }
        .into(),
        recap_hangout_min: if backend_type == "weekly_recap" {
            recap_lead_minutes(&data).round() as i32
        } else {
            0
        },
        recap_clips: if backend_type == "weekly_recap" {
            data.get("clip_count")
                .and_then(|v| v.as_i64())
                .unwrap_or(0)
                .clamp(0, i64::from(i32::MAX)) as i32
        } else {
            0
        },
        recap_longest_min: if backend_type == "weekly_recap" {
            data.get("longest_session_min")
                .and_then(|v| v.as_f64())
                .unwrap_or(0.0)
                .round() as i32
        } else {
            0
        },
        recap_seal: if backend_type == "weekly_recap" {
            let week_start = data.get("week_start").and_then(|v| v.as_i64()).unwrap_or(0);
            let week_end = data.get("week_end").and_then(|v| v.as_i64()).unwrap_or(0);
            with_seal(ctx, |seal| sealed::recap_seal(week_start, week_end, seal))
        } else {
            Default::default()
        },
        age_label: if backend_type == "weekly_recap" {
            crate::l10n_format::recap_age(
                &tr,
                recap_week_start_ms(&data),
                crate::converters::current_time_ms(),
            )
        } else {
            String::new()
        }
        .into(),
        game_name: game.into(),
        game_id: game_id.into(),
        game_short_name: game_short_name.into(),
        game_color,
        game_has_color,
        game_icon,
        game_has_icon,
        game_capsule,
        game_has_capsule,
        game_monogram: game_monogram.into(),
        game_hue_index,
        session_kind: session_kind.into(),
        duration_human: duration_human.into(),
        duration_value: duration_value.into(),
        duration_unit: duration_unit.into(),
        duration_tail: duration_tail.into(),
        peak_count,
        channel_name: channel_name.into(),
        participants_line: participants_line.into(),
        actor_avatar,
        actor_has_avatar,
        part0_id: part_id(0),
        part1_id: part_id(1),
        part2_id: part_id(2),
        part0_initials,
        part0_avatar,
        part0_has_avatar,
        part1_initials,
        part1_avatar,
        part1_has_avatar,
        part2_initials,
        part2_avatar,
        part2_has_avatar,
        participant_count,
        clip_count,
        clip_path: clip_path.into(),
        waveform,
        duration_ms,
        is_hero: false,
        snapshot_urls: Rc::new(slint::VecModel::from(
            snapshot_urls
                .into_iter()
                .map(slint::SharedString::from)
                .collect::<Vec<_>>(),
        ))
        .into(),
        is_new: false,
        was_seen,
        mvp_count,
        mvp0_name: mvp0.0.into(),
        mvp0_initials: mvp0.1.into(),
        mvp0_id: mvp0.3.as_str().into(),
        mvp0_stat: mvp0.2.into(),
        mvp1_name: mvp1.0.into(),
        mvp1_initials: mvp1.1.into(),
        mvp1_stat: mvp1.2.into(),
        mvp2_name: mvp2.0.into(),
        mvp2_initials: mvp2.1.into(),
        mvp2_stat: mvp2.2.into(),
        mvp0_avatar: mvp0_av,
        mvp0_has_avatar: mvp0_has_av,
        mvp1_avatar: mvp1_av,
        mvp1_has_avatar: mvp1_has_av,
        mvp2_avatar: mvp2_av,
        mvp2_has_avatar: mvp2_has_av,
        games_summary: recap_games_summary.into(),
        recap_active,
        recap_clipped,
        recap_games: ModelRc::new(VecModel::from(recap_games)),
        recap_games_min,
        recap_clip,
        recap_range: if is_weekly_recap {
            crate::l10n_format::week_range(
                &tr,
                data.get("week_start").and_then(|v| v.as_i64()).unwrap_or(0),
                data.get("week_end").and_then(|v| v.as_i64()).unwrap_or(0),
            )
        } else {
            String::new()
        }
        .into(),
        leaderboard: ModelRc::new(VecModel::from(recap_leaderboard)),
        awards: ModelRc::new(VecModel::from(recap_awards)),
        belts_moved: ModelRc::new(VecModel::from(recap_belts_moved)),
        belts_held: ModelRc::new(VecModel::from(recap_belts_held)),
        game_record: game_record.into(),
        game_wins,
        game_losses,
        game_draws,
        game_streak_text: game_streak_text.into(),
        game_streak_positive,
        game_winrate: game_winrate.into(),
        game_matches,
        game_verified,
        snapshot_loading: (feed_type == "session-preview" && has_snapshots) || game_clip_has_poster,
        clip_kind: if game_clip.is_some() { "game" } else { "" }.into(),
        clip_poster_path: game_clip
            .as_ref()
            .map(|g| g.local_poster.as_str())
            .unwrap_or_default()
            .into(),
        clip_uploading: game_clip.as_ref().is_some_and(|g| g.uploading),
        clip_can_play: game_clip.as_ref().is_some_and(|g| g.can_play),
        clip_id: clip_share.id.into(),
        clip_meta: clip_share.meta.into(),
        clip_link: clip_share.link.into(),
        clip_share_state: clip_share.view.state,
        clip_shared_by_me: clip_share.view.shared_by_me,
        clip_shared_by_name: clip_share.shared_by_name.into(),
        clip_shared_date: clip_share.shared_date.into(),
        clip_can_share: clip_share.view.can_share,
        clip_end_action: clip_share.view.end_action,
        clip_people: crate::clip_share::people_model(clip_share.people),
        clip_people_more: clip_share.people_more,
        snapshot_poster_ready: false,
        snapshot_error: false,
        snapshot_playback_index: 0,
        snapshot_playback_revision: 0,
        ..Default::default()
    }
}

pub fn handle(ctx: &AppContext, event: Event) {
    match event {
        Event::ClipBufferStarted => {
            log::info!("clip buffer started");
        }
        Event::ClipBufferStopped => {
            log::info!("clip buffer stopped");
        }
        Event::ClipCaptured {
            clip_id,
            path,
            duration_seconds,
            waveform,
        } => {
            log::info!(
                "clip captured: id={} path={} duration={:.1}s",
                clip_id,
                path,
                duration_seconds
            );
            crate::sounds::cue(ctx, mello_core::sounds::Sound::ClipSaved);

            // An optimistic "NEW" clip card on the feed at once
            let tr = ctx.app.global::<crate::Tr>();
            let dur_str = crate::l10n_format::duration_clock(&tr, duration_seconds as i64);
            let waveform_model: ModelRc<f32> =
                ModelRc::new(slint::VecModel::from(decode_clip_waveform(&waveform)));
            let new_card = FeedCardData {
                id: clip_id.clone().into(),
                card_type: "clip".into(),
                title: "".into(),
                subtitle: "".into(),
                timestamp: tr.get_just_now(),
                timestamp_upper: tr.get_just_now_upper(),
                duration: dur_str.into(),
                duration_ms: (duration_seconds * 1000.0).round() as i32,
                actor_name: tr.get_you(),
                actor_id: ctx.app.get_user_id(),
                actor_initials: tr.get_you_initial(),
                game_name: "".into(),
                participant_count: 1,
                clip_count: 0,
                clip_path: path.clone().into(),
                waveform: waveform_model,
                is_hero: false,
                is_new: true,
                ..Default::default()
            };

            // The clip leads the Clips zone until the feed reloads with it.
            let mut z = ctx.app.get_feed_zones();
            let mut clips: Vec<FeedCardData> = z.clips.iter().collect();
            clips.insert(0, new_card);
            z.clips = ModelRc::new(VecModel::from(clips));
            ctx.app.set_feed_zones(z);

            let crew_id = ctx.app.get_active_crew_id().to_string();
            if !crew_id.is_empty() {
                let _ = ctx.cmd_tx.send(Command::PostClip {
                    crew_id: crew_id.clone(),
                    clip_id: clip_id.clone(),
                    duration_seconds: duration_seconds as f64,
                    local_path: path.clone(),
                    waveform: waveform.clone(),
                    participants: crate::clip_share::voice_roster(ctx),
                });
                let _ = ctx.cmd_tx.send(Command::UploadClip {
                    crew_id,
                    clip_id,
                    wav_path: path,
                });
            }
        }
        Event::ClipCaptureFailed { reason } => {
            log::warn!("clip capture failed: {}", reason);
        }
        Event::ClipPosted { clip_id, event_id } => {
            log::info!("clip posted: clip_id={} event_id={}", clip_id, event_id);

            let crew_id = ctx.app.get_active_crew_id().to_string();
            if !crew_id.is_empty() {
                let _ = ctx.cmd_tx.send(Command::LoadCrewFeed { crew_id });
            }
        }
        Event::VoiceClipped { notice } => {
            // The desktop toast comes in its own change. Log it for now.
            log::info!(
                "voice clipped: crew={} channel={} clipper={} seconds={}",
                notice.crew_id,
                notice.channel_id,
                notice.clipper_id,
                notice.seconds
            );
        }
        Event::ClipUploaded { clip_id, media_url } => {
            log::info!("clip uploaded: clip_id={} media_url={}", clip_id, media_url);
        }
        Event::FeedHistoryLoaded { response } => {
            super::zones::append_history(ctx, response);
        }
        Event::FeedLoaded { response } => {
            ctx.zones_history_pending.set(0);
            let z = &response.zones;
            log::info!(
                "feed loaded for crew {}: stage {:?}, board {:?}, {} clip(s), {} session(s), {} history week(s)",
                response.crew_id,
                z.stage.kind,
                z.board.mode,
                z.clips.len(),
                z.sessions.len(),
                z.history.len()
            );
            let clip_count = z.clips.len() as i32;
            *ctx.last_feed.borrow_mut() = Some(response);
            // The feed is on screen now: what it shows counts as seen at the
            // next open. This visit keeps its own baseline, so the dot stays.
            {
                let active = ctx.app.get_active_crew_id().to_string();
                let mut s = ctx.settings.borrow_mut();
                if !active.is_empty() && s.feed_baseline_ms.contains_key(&active) {
                    s.feed_seen_ms.insert(active, head2head::now_ms());
                    s.save();
                }
            }
            super::zones::refresh(ctx);
            crate::clip_share::feed_loaded(ctx);
            super::quests::refresh_emoji_gift(ctx);
            ctx.app.set_feed_clip_count(clip_count);

            let gen = ctx.snapshot_loader.bump_generation();
            ctx.snapshot_loader
                .load_session_preview_cards(ctx.app.as_weak(), gen);

            // The clip count of the active crew's sidebar card.
            let active_crew_id = ctx.app.get_active_crew_id().to_string();
            if !active_crew_id.is_empty() {
                let crews = ctx.app.get_crews();
                for i in 0..crews.row_count() {
                    let Some(mut crew) = crews.row_data(i) else {
                        continue;
                    };
                    if crew.id == active_crew_id.as_str() {
                        crew.clip_count = clip_count;
                        crews.set_row_data(i, crew);
                        break;
                    }
                }
            }
        }
        Event::ClipPlaybackStarted {
            clip_path,
            duration_ms,
        } => {
            log::info!(
                "clip playback started: path={} duration={}ms",
                clip_path,
                duration_ms
            );
            ctx.app.set_clip_playing_path(clip_path.as_str().into());
            ctx.app.set_clip_progress(0.0);
            ctx.app.set_clip_paused(false);
            ctx.app.set_clip_anim_tick(0.0);
            let tr = ctx.app.global::<crate::Tr>();
            ctx.app
                .set_clip_position_text(crate::l10n_format::duration_clock(&tr, 0).into());
            let dur_text = crate::l10n_format::duration_clock(&tr, (duration_ms / 1000) as i64);
            ctx.app.set_clip_duration_text(dur_text.as_str().into());
            ctx.app.set_clip_duration_ms(duration_ms as i32);
        }
        Event::ClipPlaybackProgress {
            position_ms,
            duration_ms,
        } => {
            let progress = if duration_ms > 0 {
                position_ms as f32 / duration_ms as f32
            } else {
                0.0
            };
            ctx.app.set_clip_progress(progress);
            let pos_text = crate::l10n_format::duration_clock(
                &ctx.app.global::<crate::Tr>(),
                (position_ms / 1000) as i64,
            );
            ctx.app.set_clip_position_text(pos_text.as_str().into());

            // Drive animation tick (increment by ~0.15 per ~60ms progress event)
            let current = ctx.app.get_clip_anim_tick();
            ctx.app.set_clip_anim_tick(current + 0.15);
        }
        Event::ClipPlaybackFinished => {
            log::info!("clip playback finished");
            ctx.app.set_clip_playing_path("".into());
            ctx.app.set_clip_progress(0.0);
            ctx.app.set_clip_paused(false);
            ctx.app.set_clip_anim_tick(0.0);
            ctx.app.set_clip_position_text("".into());
            ctx.app.set_clip_duration_text("".into());
            ctx.app.set_clip_duration_ms(0);
        }
        _ => {}
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The functions under test, with the English `Tr` of a test window.
    fn game_session_duration_display(duration_min: i64, active_min: i64) -> String {
        super::game_session_duration_display(
            crate::l10n_format::test_tr(),
            duration_min,
            active_min,
        )
    }
    fn game_session_duration_stat(duration_min: i64, active_min: i64) -> (String, String, String) {
        super::game_session_duration_stat(crate::l10n_format::test_tr(), duration_min, active_min)
    }

    #[test]
    fn a_game_clip_plays_the_local_file_first_and_waits_for_the_upload() {
        let clip = serde_json::json!({
            "clip_type": "game",
            "actor_id": "bob",
            "local_path": "C:/clips/game_clip_1.mp4",
            "poster_url": "http://minio/crews/c/game_clip_1.jpg",
        });
        let on_this_pc = |p: &str| p.starts_with("C:/clips/");
        let nowhere = |_: &str| false;

        // The clipper: the local clip and poster, while the video uploads.
        assert_eq!(
            game_clip_fields(&clip, "bob", on_this_pc),
            Some(GameClipFields {
                play_path: "C:/clips/game_clip_1.mp4".into(),
                poster_url: "http://minio/crews/c/game_clip_1.jpg".into(),
                local_poster: "C:/clips/game_clip_1.jpg".into(),
                uploading: true,
                can_play: true,
            })
        );
        // The crew: the poster, "uploading", and nothing to play yet.
        let crew = game_clip_fields(&clip, "alice", nowhere).expect("a game clip");
        assert!(crew.uploading && !crew.can_play);
        assert_eq!(crew.local_poster, "");
        // A crewmate on the clipper's PC (two accounts): not the clipper's file.
        assert_eq!(game_clip_fields(&clip, "alice", on_this_pc), Some(crew));

        // The video is up: the crew plays the MP4.
        let mut up = clip.clone();
        up["media_url"] = "http://minio/crews/c/game_clip_1.mp4".into();
        let crew = game_clip_fields(&up, "alice", on_this_pc).expect("a game clip");
        assert_eq!(crew.play_path, "http://minio/crews/c/game_clip_1.mp4");
        assert!(!crew.uploading && crew.can_play);

        // A voice clip is not a game clip.
        let voice = serde_json::json!({ "clip_type": "voice", "media_url": "x" });
        assert_eq!(game_clip_fields(&voice, "bob", on_this_pc), None);
    }

    #[test]
    fn game_session_duration_uses_wall_time_by_default() {
        assert_eq!(game_session_duration_display(252, 0), "4h 12m");
        assert_eq!(game_session_duration_display(45, 0), "45m");
    }

    #[test]
    fn game_session_duration_uses_active_when_wall_inflated() {
        assert_eq!(game_session_duration_display(252, 65), "~1h 5m");
    }

    #[test]
    fn game_session_duration_keeps_wall_when_active_not_under_third() {
        // active * 3 must be strictly less than wall time.
        assert_eq!(game_session_duration_display(60, 20), "1h 0m");
    }

    /// The played card shows the duration with StatValue: a middle unit
    /// goes in the tail, with two digits.
    #[test]
    fn game_session_duration_splits_into_stat_parts() {
        let parts = game_session_duration_stat;
        let s = |v: &str, u: &str, t: &str| (v.to_string(), u.to_string(), t.to_string());
        assert_eq!(parts(2, 0), s("2", "m", ""));
        assert_eq!(parts(90, 0), s("1", "h", "30"));
        assert_eq!(parts(125, 0), s("2", "h", "05"));
        assert_eq!(parts(120, 0), s("2", "h", ""));
        assert_eq!(parts(252, 65), s("~1", "h", "05"));
        assert_eq!(parts(0, 0), s("", "", ""));
    }
}
