//! Sharing a game clip outside the crew in the client (CLIPS.md 16): the
//! roster a clip carries, the share dialog (`ClipShareUi`), and the corner
//! toast for a member who is in a clip that another member shared.
//!
//! The server holds the rules. `share_view` repeats them only to show the
//! right controls: a press the server refuses comes back as an error text.

use mello_core::crew_state::CrewEvent;
use mello_core::{Command, Event};
use slint::{ComponentHandle, Model, ModelRc, VecModel};

use crate::app_context::AppContext;
use crate::{ClipPlayerUi, ClipSharePerson, ClipShareUi, FeedCardData};

/// The host of a clip link as the dialog shows it. The address that goes on
/// the clipboard comes from the server.
const LINK_HOST: &str = "m3llo.app";

/// How many people of a clip the dialog shows by name.
const PEOPLE_SHOWN: usize = 3;

/// "m3llo.app/c/k7Qm2xVd", or "" with no link.
pub(crate) fn link_text(share_id: &str) -> String {
    if share_id.is_empty() {
        String::new()
    } else {
        format!("{LINK_HOST}/c/{share_id}")
    }
}

/// Who is in the voice channel of the user now, the user first: user ids.
/// Out of voice it is the user alone. The server keeps the crew members of
/// the list, so a guest in the channel does no harm here.
pub(crate) fn voice_roster(ctx: &AppContext) -> Vec<String> {
    let me = ctx.app.get_user_id().to_string();
    if me.is_empty() {
        return Vec::new();
    }
    let mut out = vec![me];
    let channel = ctx.active_voice_channel.borrow().clone();
    if channel.is_empty() {
        return out;
    }
    for ch in ctx.app.get_voice_channels().iter() {
        if ch.id.as_str() != channel {
            continue;
        }
        for m in ch.members.iter() {
            let id = m.id.to_string();
            if !id.is_empty() && !out.contains(&id) {
                out.push(id);
            }
        }
    }
    out
}

/// What a member sees of the link of a clip.
#[derive(Debug, Default, Clone, Copy, PartialEq, Eq)]
pub(crate) struct ShareView {
    /// 0: no link. 1: shared outside. 2: the link was taken down for good.
    pub state: i32,
    /// The member may open the share dialog.
    pub can_share: bool,
    pub shared_by_me: bool,
    /// The way back: 0 none, 1 stop sharing, 2 take it down.
    pub end_action: i32,
}

/// The view of `viewer_id` on the link of the clip in `data` (the clip of a
/// feed entry). `viewer_role` is the crew role: 0 owner, 1 admin, 2 member.
///
/// A clip with a roster is shared by any member; a clip with none only by
/// its clipper. The member who shared a clip stops it. The clipper, a member
/// in the clip and an owner or admin take it down; with no roster every
/// member does.
pub(crate) fn share_view(data: &serde_json::Value, viewer_id: &str, viewer_role: i32) -> ShareView {
    let text = |key: &str| data.get(key).and_then(|v| v.as_str()).unwrap_or("");
    if text("clip_type") != "game" || viewer_id.is_empty() {
        return ShareView::default();
    }
    let roster: Vec<&str> = data
        .get("participants")
        .and_then(|v| v.as_array())
        .map(|a| a.iter().filter_map(|v| v.as_str()).collect())
        .unwrap_or_default();
    let clipper = text("actor_id") == viewer_id;
    if data
        .get("share_blocked")
        .and_then(|v| v.as_bool())
        .unwrap_or(false)
    {
        return ShareView {
            state: 2,
            ..Default::default()
        };
    }
    if text("share_id").is_empty() {
        return ShareView {
            can_share: !text("media_url").is_empty() && (clipper || !roster.is_empty()),
            ..Default::default()
        };
    }
    let shared_by_me = text("shared_by") == viewer_id;
    let end_action = if shared_by_me {
        1
    } else if clipper || viewer_role <= 1 || roster.is_empty() || roster.contains(&viewer_id) {
        2
    } else {
        0
    };
    ShareView {
        state: 1,
        can_share: true,
        shared_by_me,
        end_action,
    }
}

/// The crew role of the user in the open crew: 0 owner, 1 admin, 2 member.
pub(crate) fn viewer_role(ctx: &AppContext) -> i32 {
    let me = ctx.app.get_user_id();
    ctx.app
        .get_members()
        .iter()
        .find(|m| m.id == me)
        .map(|m| m.role)
        .unwrap_or(2)
}

/// The people of a clip for the dialog: the first three, and how many more.
/// A name comes from the member list, else from the clip.
pub(crate) fn people(ctx: &AppContext, data: &serde_json::Value) -> (Vec<ClipSharePerson>, i32) {
    let list = |key: &str| -> Vec<String> {
        data.get(key)
            .and_then(|v| v.as_array())
            .map(|a| {
                a.iter()
                    .filter_map(|v| v.as_str().map(String::from))
                    .collect()
            })
            .unwrap_or_default()
    };
    let ids = list("participants");
    let names = list("participant_names");
    let aligned = names.len() == ids.len();
    let members: Vec<crate::MemberData> = ctx.app.get_members().iter().collect();
    let shown = ids
        .iter()
        .enumerate()
        .take(PEOPLE_SHOWN)
        .map(|(i, id)| person(ctx, &members, id, if aligned { &names[i] } else { "" }))
        .collect();
    (shown, ids.len().saturating_sub(PEOPLE_SHOWN) as i32)
}

fn person(
    ctx: &AppContext,
    members: &[crate::MemberData],
    id: &str,
    fallback_name: &str,
) -> ClipSharePerson {
    let name = members
        .iter()
        .find(|m| m.id.as_str() == id)
        .map(|m| m.name.to_string())
        .filter(|n| !n.is_empty())
        .unwrap_or_else(|| fallback_name.to_string());
    let (avatar, has_avatar) = match ctx.avatar_cache.borrow().get(id) {
        Some(img) => (img.clone(), true),
        None => (slint::Image::default(), false),
    };
    ClipSharePerson {
        id: id.into(),
        initials: crate::converters::make_initials(&name).into(),
        name: name.into(),
        color_index: crate::converters::avatar_color_index(id),
        avatar,
        has_avatar,
    }
}

/// The fields of the dialog that follow the clip: all but the state of a
/// running call (`busy`, `copied`, `error`, `end-armed`).
fn fill(ctx: &AppContext, card: &FeedCardData) {
    let ui = ctx.app.global::<ClipShareUi>();
    ui.set_crew_id(ctx.app.get_active_crew_id());
    ui.set_clip_id(card.clip_id.clone());
    ui.set_poster(card.snapshot_poster.clone());
    ui.set_has_poster(card.snapshot_poster_ready);
    ui.set_clipper_name(card.actor_name.clone());
    ui.set_meta(card.clip_meta.clone());
    ui.set_length(card.duration.clone());
    ui.set_in_clip(card.clip_people.clone());
    ui.set_in_clip_more(card.clip_people_more);
    ui.set_link(card.clip_link.clone());
    ui.set_shared_by_me(card.clip_shared_by_me);
    ui.set_shared_by_name(card.clip_shared_by_name.clone());
    ui.set_shared_date(card.clip_shared_date.clone());
    ui.set_end_action(card.clip_end_action);
    ui.set_blocked(card.clip_share_state == 2);
}

/// Windows: the native presenter shows the clip over the window, so it
/// would cover the dialog. Its picture hides while the dialog is open.
fn show_clip_picture(ctx: &AppContext, visible: bool) {
    #[cfg(target_os = "windows")]
    if let Some(presenter) = ctx.dcomp_presenter.borrow().as_ref() {
        presenter.set_content_visible(visible);
    }
    #[cfg(not(target_os = "windows"))]
    let _ = (ctx, visible);
}

/// Open the share dialog for the clip of a feed card: SHARE in the player,
/// SHARED OUTSIDE on the card, VIEW on the toast.
pub(crate) fn open_for(ctx: &AppContext, card_id: &str) {
    let Some(card) = crate::handlers::clip::clip_card(&ctx.app, |c| c.id.as_str() == card_id)
    else {
        return;
    };
    open(ctx, &card);
}

fn open(ctx: &AppContext, card: &FeedCardData) {
    if !card.clip_can_share {
        return;
    }
    let ui = ctx.app.global::<ClipShareUi>();
    fill(ctx, card);
    ui.set_busy(false);
    ui.set_copied(false);
    ui.set_end_armed(false);
    ui.set_error("".into());
    ui.set_toast_open(false);
    // The clip stops under the dialog.
    let player = ctx.app.global::<ClipPlayerUi>();
    if player.get_open() {
        if !player.get_paused() && !player.get_ended() {
            let _ = ctx.cmd_tx.send(Command::SetGameClipPaused { paused: true });
        }
        show_clip_picture(ctx, false);
    }
    ui.set_open(true);
    log::info!("UI: share dialog for clip {}", card.clip_id);
}

fn close(ctx: &AppContext) {
    ctx.app.global::<ClipShareUi>().set_open(false);
    if ctx.app.global::<ClipPlayerUi>().get_open() {
        show_clip_picture(ctx, true);
    }
}

/// After the feed loaded: the open dialog and the open player follow the
/// clip, which another member can share or take down at any time.
pub(crate) fn feed_loaded(ctx: &AppContext) {
    let player = ctx.app.global::<ClipPlayerUi>();
    if player.get_open() {
        let card_id = player.get_card_id();
        let can = crate::handlers::clip::clip_card(&ctx.app, |c| c.id == card_id)
            .is_some_and(|c| c.clip_can_share);
        player.set_can_share(can);
    }
    let ui = ctx.app.global::<ClipShareUi>();
    if !ui.get_open() {
        return;
    }
    let clip_id = ui.get_clip_id();
    if let Some(card) = crate::handlers::clip::clip_card(&ctx.app, |c| c.clip_id == clip_id) {
        fill(ctx, &card);
    }
}

pub(crate) fn wire(ctx: &AppContext) {
    let ui = ctx.app.global::<ClipShareUi>();

    // Strong `AppContext` clones: the dialog reads the feed and the avatar
    // cache. `Harness::drop` clears these callbacks, or the window would own
    // itself.
    let c = ctx.clone();
    ui.on_open_for(move |card_id| open_for(&c, card_id.as_str()));
    let c = ctx.clone();
    ui.on_close(move || close(&c));

    let app_weak = ctx.app.as_weak();
    let cmd = ctx.cmd_tx.clone();
    ui.on_copy_link(move || {
        let Some(app) = app_weak.upgrade() else {
            return;
        };
        let ui = app.global::<ClipShareUi>();
        if ui.get_busy() || ui.get_blocked() {
            return;
        }
        ui.set_busy(true);
        ui.set_error("".into());
        // A clip that has a link answers with it: one call for both.
        let _ = cmd.send(Command::CreateClipLink {
            crew_id: ui.get_crew_id().to_string(),
            clip_id: ui.get_clip_id().to_string(),
        });
    });

    let app_weak = ctx.app.as_weak();
    let cmd = ctx.cmd_tx.clone();
    ui.on_end_link(move || {
        let Some(app) = app_weak.upgrade() else {
            return;
        };
        let ui = app.global::<ClipShareUi>();
        if ui.get_busy() || ui.get_end_action() == 0 {
            return;
        }
        // A takedown is for good: it needs a second press.
        if ui.get_end_action() == 2 && !ui.get_end_armed() {
            ui.set_end_armed(true);
            return;
        }
        ui.set_busy(true);
        ui.set_error("".into());
        let _ = cmd.send(Command::EndClipLink {
            crew_id: ui.get_crew_id().to_string(),
            clip_id: ui.get_clip_id().to_string(),
        });
    });

    let c = ctx.clone();
    ui.on_toast_view(move || {
        let ui = c.app.global::<ClipShareUi>();
        let clip_id = ui.get_toast_clip_id();
        ui.set_toast_open(false);
        if let Some(card) = crate::handlers::clip::clip_card(&c.app, |card| card.clip_id == clip_id)
        {
            open(&c, &card);
        }
    });
    let app_weak = ctx.app.as_weak();
    ui.on_toast_dismissed(move || {
        if let Some(app) = app_weak.upgrade() {
            app.global::<ClipShareUi>().set_toast_open(false);
        }
    });
}

/// The text for a failed call. `token` is the stable error code of the
/// server.
fn failure_text(ctx: &AppContext, token: Option<&str>) -> slint::SharedString {
    let tr = ctx.app.global::<crate::Tr>();
    match token {
        None => tr.get_gift_no_answer(),
        Some("CLIP_SHARE_BLOCKED") => tr.get_clip_share_error_blocked(),
        Some("CLIP_SHARE_CLIPPER_ONLY") => tr.get_clip_share_error_clipper_only(),
        Some("CLIP_NOT_SHAREABLE") => tr.get_clip_share_error_not_ready(),
        Some("CLIP_UNSHARE_NOT_ALLOWED") => tr.get_clip_share_error_not_yours(),
        Some("NOT_A_MEMBER") => tr.get_gift_error_not_a_member(),
        Some(_) => tr.get_server_error_generic(),
    }
}

pub(crate) fn handle(ctx: &AppContext, event: Event) {
    let ui = ctx.app.global::<ClipShareUi>();
    let for_dialog = |crew_id: &str, clip_id: &str| {
        ui.get_open()
            && ui.get_crew_id().as_str() == crew_id
            && ui.get_clip_id().as_str() == clip_id
    };
    match event {
        Event::ClipLinkReady {
            crew_id,
            clip_id,
            share_id,
            url,
            shared_by,
        } => {
            if !for_dialog(&crew_id, &clip_id) {
                return;
            }
            ui.set_busy(false);
            if ui.get_link().is_empty() {
                // The clip had no link when the dialog opened. The server
                // says who made this one: this member now, or another member
                // a moment before. The feed load that follows fills in the
                // other member's name and this member's way back.
                let mine = !shared_by.is_empty() && shared_by == ctx.app.get_user_id().as_str();
                ui.set_shared_by_me(mine);
                ui.set_shared_by_name("".into());
                ui.set_shared_date(
                    crate::l10n_format::day_month_short(
                        &ctx.app.global::<crate::Tr>(),
                        crate::l10n_format::civil_day(crate::converters::current_time_ms()),
                    )
                    .into(),
                );
                ui.set_end_action(if mine { 1 } else { 0 });
            }
            ui.set_link(link_text(&share_id).into());
            if copy_to_clipboard(&url) {
                log::info!("[clip-link] copied {url}");
                ui.set_copied(true);
                let _ = ctx.cmd_tx.send(Command::ClipLinkUsed {
                    share_id,
                    target: "copy".into(),
                });
            } else {
                ui.set_error(ctx.app.global::<crate::Tr>().get_server_error_generic());
            }
        }
        Event::ClipLinkEnded {
            crew_id,
            clip_id,
            blocked,
        } => {
            if !for_dialog(&crew_id, &clip_id) {
                return;
            }
            ui.set_busy(false);
            ui.set_copied(false);
            ui.set_end_armed(false);
            ui.set_end_action(0);
            ui.set_link("".into());
            ui.set_blocked(blocked);
        }
        Event::ClipLinkFailed {
            crew_id,
            clip_id,
            token,
        } => {
            if !for_dialog(&crew_id, &clip_id) {
                return;
            }
            ui.set_busy(false);
            ui.set_end_armed(false);
            ui.set_error(failure_text(ctx, token.as_deref()));
        }
        _ => {}
    }
}

/// The crew event `clip_shared`: a member shared a clip. A member who is in
/// the clip gets the corner toast, in the open crew. It returns true for the
/// event, so the caller loads nothing more: `feed_changed` comes with it.
pub(crate) fn on_crew_event(ctx: &AppContext, event: &CrewEvent) -> bool {
    if event.event != "clip_shared" {
        return false;
    }
    let me = ctx.app.get_user_id();
    let text = |key: &str| event.data.get(key).and_then(|v| v.as_str()).unwrap_or("");
    let in_clip = event
        .data
        .get("in_clip")
        .and_then(|v| v.as_array())
        .is_some_and(|a| a.iter().any(|v| v.as_str() == Some(me.as_str())));
    let sharer = text("shared_by");
    if me.is_empty()
        || !in_clip
        || sharer == me.as_str()
        || ctx.app.get_active_crew_id() != event.crew_id.as_str()
    {
        return true;
    }
    let members: Vec<crate::MemberData> = ctx.app.get_members().iter().collect();
    let ui = ctx.app.global::<ClipShareUi>();
    ui.set_toast_sharer(person(ctx, &members, sharer, ""));
    ui.set_toast_clip_id(text("clip_id").into());
    ui.set_toast_open(true);
    log::info!(
        "UI: a member shared clip {} with this member in it",
        text("clip_id")
    );
    true
}

/// Never the system clipboard in a test.
fn copy_to_clipboard(text: &str) -> bool {
    #[cfg(test)]
    {
        COPIED.with(|c| c.borrow_mut().push(text.to_string()));
        true
    }
    #[cfg(not(test))]
    {
        arboard::Clipboard::new()
            .and_then(|mut c| c.set_text(text))
            .is_ok()
    }
}

#[cfg(test)]
thread_local! {
    static COPIED: std::cell::RefCell<Vec<String>> = const { std::cell::RefCell::new(Vec::new()) };
}

/// The links copied since the last call, on this thread.
#[cfg(test)]
pub(crate) fn take_copied() -> Vec<String> {
    COPIED.with(|c| std::mem::take(&mut *c.borrow_mut()))
}

/// The people of a clip as a model.
pub(crate) fn people_model(people: Vec<ClipSharePerson>) -> ModelRc<ClipSharePerson> {
    ModelRc::new(VecModel::from(people))
}
