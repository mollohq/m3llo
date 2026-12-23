//! Facecam in the client (specs/12-STREAMING.md, "Facecam"): the user's
//! camera in the stream they host.
//!
//! The state is in the `FacecamUi` global. This module wires its callbacks
//! to the core, keeps the place per game and the chosen camera in the
//! settings, and shows the preview picture while a preview is on screen.
//!
//! Facecam is off at each app start: the switch is never saved.

use std::cell::RefCell;

use mello_core::{CameraPlace, CameraStatus, Command, Event};
use slint::{ComponentHandle, Model, ModelRc, VecModel};

use crate::app_context::AppContext;
use crate::{AudioDeviceData, FacecamUi, MainWindow};

thread_local! {
    /// The timer that moves the preview picture to the UI, while a preview
    /// is on screen. UI thread only.
    static PREVIEW_TIMER: RefCell<Option<slint::Timer>> = const { RefCell::new(None) };
}

/// This build can put a camera into a stream: Windows and macOS. With the
/// test camera set (the gates) every platform shows the controls and the
/// preview, so the flows run on every machine.
fn supported() -> bool {
    cfg!(any(target_os = "windows", target_os = "macos"))
        || std::env::var_os("MELLO_TEST_CAMERA").is_some_and(|v| !v.is_empty())
}

/// The key of a place in the settings: the detected game, or "" for a
/// window or the whole screen.
fn place_key(app: &MainWindow) -> String {
    if app.get_game_active() {
        app.get_game_id().to_string()
    } else {
        String::new()
    }
}

fn status_code(status: CameraStatus) -> i32 {
    match status {
        CameraStatus::Closed => 0,
        CameraStatus::Opening => 1,
        CameraStatus::Open => 2,
        CameraStatus::Failed => 3,
    }
}

/// The camera in use for a saved choice: the saved one when it is there,
/// else the first one. `None` with no camera.
pub(crate) fn camera_in_use<'a>(
    cameras: &'a [mello_core::CameraDevice],
    saved: &str,
) -> Option<&'a mello_core::CameraDevice> {
    cameras
        .iter()
        .find(|c| !saved.is_empty() && c.id == saved)
        .or_else(|| cameras.first())
}

/// A preview shows the camera: the camera panel, and the CAMERA section of
/// Settings while Facecam is on or while its test runs. Settings alone never
/// opens a camera: the test starts with a press of Start Test.
pub(crate) fn preview_wanted(
    panel_open: bool,
    settings_visible: bool,
    on: bool,
    settings_test: bool,
) -> bool {
    panel_open || (settings_visible && (on || settings_test))
}

/// The camera test of Settings may run: its section is on screen, Facecam is
/// off (with it on the picture is there already), no stream is hosted, there
/// is a camera and m3llo may use it.
pub(crate) fn test_allowed(
    settings_visible: bool,
    on: bool,
    hosting: bool,
    has_camera: bool,
    need_permission: bool,
) -> bool {
    settings_visible && !on && !hosting && has_camera && !need_permission
}

/// Ends the camera test of Settings when it may not run any more. True when
/// it ended: the caller syncs the preview.
fn end_test_if_not_allowed(app: &MainWindow) -> bool {
    let ui = app.global::<FacecamUi>();
    if !ui.get_settings_test() {
        return false;
    }
    if test_allowed(
        ui.get_settings_visible(),
        ui.get_on(),
        ui.get_hosting(),
        !ui.get_device_name().is_empty(),
        ui.get_need_permission(),
    ) {
        return false;
    }
    log::info!("[facecam] the camera test of Settings ends");
    ui.set_settings_test(false);
    true
}

/// Tells the core whether a preview is on screen and starts or stops the
/// picture timer.
fn sync_preview(app: &MainWindow, cmd: &tokio::sync::mpsc::UnboundedSender<Command>) {
    let ui = app.global::<FacecamUi>();
    let open = preview_wanted(
        ui.get_panel_open(),
        ui.get_settings_visible(),
        ui.get_on(),
        ui.get_settings_test(),
    );
    if open == ui.get_preview_open() {
        return;
    }
    ui.set_preview_open(open);
    let _ = cmd.send(Command::SetCameraPreview { open });
    if !open {
        PREVIEW_TIMER.with(|t| t.borrow_mut().take());
        ui.set_has_preview(false);
        return;
    }
    let timer = slint::Timer::default();
    let app_weak = app.as_weak();
    timer.start(
        slint::TimerMode::Repeated,
        std::time::Duration::from_millis(33),
        move || {
            let Some(app) = app_weak.upgrade() else {
                return;
            };
            let frame = mello_core::facecam::preview_slot()
                .lock()
                .ok()
                .and_then(|mut slot| slot.take());
            if let Some((w, h, rgba)) = frame {
                let buf =
                    slint::SharedPixelBuffer::<slint::Rgba8Pixel>::clone_from_slice(&rgba, w, h);
                let ui = app.global::<FacecamUi>();
                ui.set_preview(slint::Image::from_rgba8(buf));
                ui.set_has_preview(true);
            }
        },
    );
    PREVIEW_TIMER.with(|t| *t.borrow_mut() = Some(timer));
}

/// Takes the place of the detected game from the settings (top right,
/// medium for a game with none), shows it and sends it to the core.
fn apply_place(ctx: &AppContext) {
    let ui = ctx.app.global::<FacecamUi>();
    let key = place_key(&ctx.app);
    let place = ctx
        .settings
        .borrow()
        .camera_places
        .get(&key)
        .copied()
        .map(|p| CameraPlace::sanitized(p.spot, p.size))
        .unwrap_or_default();
    ui.set_spot(place.spot as i32);
    ui.set_size(place.size as i32);
    // A label: upper case, as every label of the app.
    ui.set_game_name(if ctx.app.get_game_active() {
        ctx.app.get_game_name().to_uppercase().into()
    } else {
        "".into()
    });
    let _ = ctx.cmd_tx.send(Command::SetFacecamPlace {
        spot: place.spot,
        size: place.size,
    });
}

/// The STREAM menu or Settings opens: the list of cameras is read then, and
/// not at the app start, so a client that never uses a camera never loads
/// the camera parts of the OS.
pub(crate) fn list_cameras(app: &MainWindow, cmd: &tokio::sync::mpsc::UnboundedSender<Command>) {
    if app.global::<FacecamUi>().get_supported() {
        let _ = cmd.send(Command::ListCameras);
    }
}

/// Ten times per second, from the poll loop: what follows other state.
///
/// - The place follows the detected game: each game has its HUD somewhere
///   else, so each game has its place.
/// - The core gets the saved camera and the saved "Follow my head".
/// - The CAMERA section of Settings comes on screen or leaves it.
pub(crate) fn tick(ctx: &AppContext) {
    let ui = ctx.app.global::<FacecamUi>();
    if !ui.get_supported() {
        return;
    }
    let key = place_key(&ctx.app);
    if ui.get_synced_place_key().as_str() != key {
        ui.set_synced_place_key(key.into());
        apply_place(ctx);
    }
    let device = ctx.settings.borrow().camera_device.clone();
    if ui.get_synced_device().as_str() != device {
        ui.set_synced_device(device.clone().into());
        let _ = ctx.cmd_tx.send(Command::SetCameraDevice { id: device });
    }
    // The count belongs to one stream.
    if !ctx.app.get_is_hosting() && ui.get_frames_in_stream() != 0 {
        ui.set_frames_in_stream(0);
    }
    let follow = ctx.settings.borrow().camera_follow_head;
    if ui.get_synced_follow() != i32::from(follow) {
        ui.set_synced_follow(i32::from(follow));
        ui.set_follow_head(follow);
        let _ = ctx.cmd_tx.send(Command::SetCameraFollowHead { follow });
    }
    let visible = ctx.app.get_settings_open() && ctx.app.get_settings_active_tab() == 2;
    let visible_changed = visible != ui.get_settings_visible();
    if visible_changed {
        ui.set_settings_visible(visible);
        if visible {
            list_cameras(&ctx.app, &ctx.cmd_tx);
        }
    }
    // The camera test of Settings ends when its section leaves the screen
    // and when a stream starts: the camera does not stay open after it.
    let hosting = ctx.app.get_is_hosting();
    if hosting != ui.get_hosting() {
        ui.set_hosting(hosting);
    }
    let test_ended = end_test_if_not_allowed(&ctx.app);
    if visible_changed || test_ended {
        sync_preview(&ctx.app, &ctx.cmd_tx);
    }
}

/// A stream that the stream key started is live. With Facecam on the user
/// is in a game and sees no bar: true means "say that the camera is on".
pub(crate) fn camera_goes_out(app: &MainWindow) -> bool {
    let ui = app.global::<FacecamUi>();
    ui.get_supported() && ui.get_on()
}

pub fn wire(ctx: &AppContext) {
    let ui = ctx.app.global::<FacecamUi>();
    ui.set_supported(supported());
    ui.set_on(false);

    // The switch: the menu row and the panel's button.
    {
        let app_weak = ctx.app.as_weak();
        let cmd = ctx.cmd_tx.clone();
        let settings = ctx.settings.clone();
        ui.on_toggled(move |on| {
            let Some(app) = app_weak.upgrade() else {
                return;
            };
            let ui = app.global::<FacecamUi>();
            // A switch with no camera behind it stays off.
            if on && ui.get_device_name().is_empty() {
                return;
            }
            // macOS: the camera is not allowed yet. The switch stays off and
            // the panel opens: its Camera row has ALLOW.
            if on && ui.get_need_permission() {
                log::info!("[facecam] switch on with no camera permission: the panel opens");
                ui.set_panel_open(true);
                sync_preview(&app, &cmd);
                return;
            }
            log::info!("[facecam] switch {}", if on { "on" } else { "off" });
            ui.set_on(on);
            // The test of Settings never changes the switch, and the switch
            // ends the test: from here the preview follows the switch.
            end_test_if_not_allowed(&app);
            let _ = cmd.send(Command::SetFacecam { on });
            // The first time ever: the panel opens by itself, so the user
            // sees the picture before the crew does.
            if on && !settings.borrow().facecam_panel_seen {
                {
                    let mut s = settings.borrow_mut();
                    s.facecam_panel_seen = true;
                    s.save();
                }
                ui.set_panel_open(true);
            }
            sync_preview(&app, &cmd);
        });
    }
    // SET UP.
    {
        let app_weak = ctx.app.as_weak();
        let cmd = ctx.cmd_tx.clone();
        let settings = ctx.settings.clone();
        ui.on_set_up(move || {
            let Some(app) = app_weak.upgrade() else {
                return;
            };
            if !settings.borrow().facecam_panel_seen {
                let mut s = settings.borrow_mut();
                s.facecam_panel_seen = true;
                s.save();
            }
            app.global::<FacecamUi>().set_panel_open(true);
            sync_preview(&app, &cmd);
        });
    }
    {
        let app_weak = ctx.app.as_weak();
        let cmd = ctx.cmd_tx.clone();
        ui.on_panel_closed(move || {
            let Some(app) = app_weak.upgrade() else {
                return;
            };
            app.global::<FacecamUi>().set_panel_open(false);
            sync_preview(&app, &cmd);
        });
    }
    // The spot and the size, kept per game.
    {
        let app_weak = ctx.app.as_weak();
        let cmd = ctx.cmd_tx.clone();
        let settings = ctx.settings.clone();
        ui.on_place_changed(move |spot, size| {
            let Some(app) = app_weak.upgrade() else {
                return;
            };
            let place = CameraPlace::sanitized(spot.max(0) as u32, size.max(0) as u32);
            let ui = app.global::<FacecamUi>();
            ui.set_spot(place.spot as i32);
            ui.set_size(place.size as i32);
            {
                let mut s = settings.borrow_mut();
                s.camera_places.insert(place_key(&app), place);
                s.save();
            }
            let _ = cmd.send(Command::SetFacecamPlace {
                spot: place.spot,
                size: place.size,
            });
        });
    }
    // "Follow my head", in the panel and in Settings.
    {
        let app_weak = ctx.app.as_weak();
        let cmd = ctx.cmd_tx.clone();
        let settings = ctx.settings.clone();
        ui.on_follow_toggled(move |follow| {
            let Some(app) = app_weak.upgrade() else {
                return;
            };
            let ui = app.global::<FacecamUi>();
            ui.set_follow_head(follow);
            ui.set_synced_follow(i32::from(follow));
            {
                let mut s = settings.borrow_mut();
                s.camera_follow_head = follow;
                s.save();
            }
            let _ = cmd.send(Command::SetCameraFollowHead { follow });
        });
    }
    // Start Test and Stop Testing in the CAMERA section of Settings: the
    // camera opens for the preview there, and closes again. The switch and
    // the stream are not touched.
    {
        let app_weak = ctx.app.as_weak();
        let cmd = ctx.cmd_tx.clone();
        ui.on_settings_test_toggled(move || {
            let Some(app) = app_weak.upgrade() else {
                return;
            };
            let ui = app.global::<FacecamUi>();
            let start = !ui.get_settings_test();
            if start
                && !test_allowed(
                    ui.get_settings_visible(),
                    ui.get_on(),
                    ui.get_hosting(),
                    !ui.get_device_name().is_empty(),
                    ui.get_need_permission(),
                )
            {
                return;
            }
            log::info!(
                "[facecam] the camera test of Settings {}",
                if start { "starts" } else { "stops" }
            );
            ui.set_settings_test(start);
            sync_preview(&app, &cmd);
        });
    }
    // macOS: ALLOW on the Camera row. The one place that asks for the
    // camera: never the app start, never the start of a stream.
    {
        let cmd = ctx.cmd_tx.clone();
        ui.on_allow_camera(move || {
            log::info!("UI: allow the camera for Facecam");
            let _ = cmd.send(Command::RequestCameraPermission);
        });
    }
    // The camera.
    {
        let app_weak = ctx.app.as_weak();
        let cmd = ctx.cmd_tx.clone();
        let settings = ctx.settings.clone();
        ui.on_device_selected(move |id| {
            let Some(app) = app_weak.upgrade() else {
                return;
            };
            let ui = app.global::<FacecamUi>();
            let id = id.to_string();
            if let Some(camera) = ui.get_cameras().iter().find(|c| c.id.as_str() == id) {
                ui.set_device_name(camera.name.clone());
            }
            ui.set_device_id(id.clone().into());
            {
                let mut s = settings.borrow_mut();
                s.camera_device = id.clone();
                s.save();
            }
            ui.set_synced_device(id.clone().into());
            let _ = cmd.send(Command::SetCameraDevice { id });
        });
    }
}

/// The Facecam events of the core.
pub fn handle(ctx: &AppContext, event: Event) {
    let ui = ctx.app.global::<FacecamUi>();
    match event {
        Event::CamerasListed { cameras } => {
            let saved = ctx.settings.borrow().camera_device.clone();
            let in_use = camera_in_use(&cameras, &saved).cloned();
            let rows: Vec<AudioDeviceData> = cameras
                .iter()
                .enumerate()
                .map(|(i, c)| AudioDeviceData {
                    id: c.id.clone().into(),
                    name: c.name.clone().into(),
                    is_default: i == 0,
                })
                .collect();
            ui.set_cameras(ModelRc::new(VecModel::from(rows)));
            match in_use {
                Some(camera) => {
                    ui.set_device_id(camera.id.into());
                    ui.set_device_name(camera.name.into());
                }
                None => {
                    ui.set_device_id("".into());
                    ui.set_device_name("".into());
                    // No camera, no test.
                    if end_test_if_not_allowed(&ctx.app) {
                        sync_preview(&ctx.app, &ctx.cmd_tx);
                    }
                    // The camera is gone: the switch goes off with it.
                    if ui.get_on() {
                        log::info!("[facecam] no camera left: switch off");
                        ui.set_on(false);
                        let _ = ctx.cmd_tx.send(Command::SetFacecam { on: false });
                        sync_preview(&ctx.app, &ctx.cmd_tx);
                    }
                }
            }
        }
        Event::StreamCameraFrames { frames } => {
            ui.set_frames_in_stream(frames.min(i32::MAX as u64) as i32);
        }
        Event::CameraStatusChanged { status } => {
            ui.set_camera_status(status_code(status));
            if status != CameraStatus::Open {
                ui.set_has_preview(false);
            }
        }
        Event::CameraPermissionChanged { allowed } => {
            if ui.get_need_permission() == allowed {
                log::info!(
                    "[facecam] camera permission: {}",
                    if allowed { "allowed" } else { "not allowed" }
                );
            }
            ui.set_need_permission(!allowed);
            if end_test_if_not_allowed(&ctx.app) {
                sync_preview(&ctx.app, &ctx.cmd_tx);
            }
            // No permission, no camera in the stream: the switch goes off,
            // so the pill never says that a camera is on.
            if !allowed && ui.get_on() {
                ui.set_on(false);
                let _ = ctx.cmd_tx.send(Command::SetFacecam { on: false });
                sync_preview(&ctx.app, &ctx.cmd_tx);
            }
        }
        _ => {}
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use mello_core::CameraDevice;

    fn camera(id: &str, name: &str) -> CameraDevice {
        CameraDevice {
            id: id.into(),
            name: name.into(),
        }
    }

    #[test]
    fn the_saved_camera_is_used_when_it_is_there_else_the_first() {
        let cameras = vec![camera("a", "Front"), camera("b", "Desk")];
        assert_eq!(
            camera_in_use(&cameras, "b").map(|c| c.id.as_str()),
            Some("b")
        );
        // Nothing saved, or a camera that is unplugged now: the first.
        assert_eq!(
            camera_in_use(&cameras, "").map(|c| c.id.as_str()),
            Some("a")
        );
        assert_eq!(
            camera_in_use(&cameras, "gone").map(|c| c.id.as_str()),
            Some("a")
        );
        assert!(camera_in_use(&[], "a").is_none());
    }

    #[test]
    fn settings_alone_never_opens_a_camera() {
        // The CAMERA section on screen with Facecam off: no preview.
        assert!(!preview_wanted(false, true, false, false));
        // With Facecam on it shows the picture.
        assert!(preview_wanted(false, true, true, false));
        // The panel is a press about the camera: it shows it, on or off.
        assert!(preview_wanted(true, false, false, false));
        assert!(!preview_wanted(false, false, true, false));
    }

    #[test]
    fn the_settings_test_shows_the_camera_only_while_its_section_is_on_screen() {
        // Start Test: the picture, with Facecam off.
        assert!(preview_wanted(false, true, false, true));
        // The section is gone: a test flag alone opens nothing.
        assert!(!preview_wanted(false, false, false, true));
    }

    #[test]
    fn the_settings_test_runs_only_with_facecam_off_a_camera_and_no_stream() {
        assert!(test_allowed(true, false, false, true, false));
        assert!(
            !test_allowed(false, false, false, true, false),
            "section off screen"
        );
        assert!(!test_allowed(true, true, false, true, false), "Facecam on");
        assert!(
            !test_allowed(true, false, true, true, false),
            "a hosted stream"
        );
        assert!(!test_allowed(true, false, false, false, false), "no camera");
        assert!(!test_allowed(true, false, false, true, true), "not allowed");
    }
}
