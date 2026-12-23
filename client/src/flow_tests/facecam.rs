//! Facecam: the camera row of the STREAM menu, the camera panel, the mark
//! on the source pill, the place per game and the stream key notice
//! (specs/12-STREAMING.md, "Facecam").

use mello_core::{CameraDevice, CameraPlace, CameraStatus};
use slint::ComponentHandle;

use super::*;
use crate::FacecamUi;

/// A signed-in user with a crew, a wide window and a build that can put a
/// camera into a stream. No camera is known yet.
fn facecam_ready(h: &mut Harness) {
    app_with_crew_of(h, 1);
    h.app()
        .window()
        .set_size(slint::PhysicalSize::new(1600, 1000));
    h.app().global::<FacecamUi>().set_supported(true);
    h.pump();
    let _ = h.commands();
}

/// The caret beside STREAM (and beside END STREAM while live).
fn open_stream_menu(h: &mut Harness) {
    h.click_label("Stream options");
    assert!(h.app().get_source_menu_open(), "the caret opens the menu");
}

/// A click outside the panel, as main.slint handles it.
fn close_panel(h: &mut Harness) {
    h.app().set_source_menu_open(false);
    h.app().global::<FacecamUi>().invoke_panel_closed();
    h.pump();
}

fn one_camera(h: &mut Harness) {
    h.emit(Event::CamerasListed {
        cameras: vec![CameraDevice {
            id: "cam-a".into(),
            name: "HD Pro Webcam C920".into(),
        }],
    });
}

fn facecam_commands(cmds: &[Command]) -> Vec<&Command> {
    cmds.iter()
        .filter(|c| {
            matches!(
                c,
                Command::SetFacecam { .. }
                    | Command::SetFacecamPlace { .. }
                    | Command::SetCameraDevice { .. }
                    | Command::SetCameraPreview { .. }
                    | Command::ListCameras
            )
        })
        .collect()
}

/// Facecam is off at each app start, whatever the last run did, and the
/// settings hold no switch to turn it on.
#[test]
fn facecam_is_off_at_each_app_start() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    one_camera(&mut h);
    open_stream_menu(&mut h);
    h.click_label("Facecam");
    assert!(h.app().global::<FacecamUi>().get_on());

    let h2 = h.restart();
    assert!(!h2.app().global::<FacecamUi>().get_on());
    let saved = serde_json::to_string(&*h2.settings().borrow()).expect("settings");
    assert!(
        !saved.contains("facecam_on"),
        "the on state is never saved: {saved}"
    );
}

/// Opening the STREAM menu reads the camera list: the row names the camera.
#[test]
fn the_menu_reads_the_cameras_and_the_row_names_the_camera() {
    let mut h = Harness::new();
    facecam_ready(&mut h);

    open_stream_menu(&mut h);
    h.pump();
    let cmds = h.commands();
    assert!(
        cmds.iter().any(|c| matches!(c, Command::ListCameras)),
        "the menu asks for the cameras: {cmds:?}"
    );
    // Until the answer there is no camera: no switch, no SET UP.
    assert!(h.controls_labelled("Facecam").is_empty());
    assert!(h.controls_labelled("SET UP").is_empty());

    one_camera(&mut h);
    let ui = h.app().global::<FacecamUi>();
    assert_eq!(ui.get_device_name().as_str(), "HD Pro Webcam C920");
    assert_eq!(h.controls_labelled("Facecam").len(), 1);
    assert_eq!(h.controls_labelled("SET UP").len(), 1);
}

/// The switch turns Facecam on and off. The first time ever, the camera
/// panel opens by itself and shows the picture; after that it does not.
#[test]
fn the_switch_turns_facecam_on_and_the_panel_opens_the_first_time_only() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    one_camera(&mut h);
    open_stream_menu(&mut h);
    h.pump();
    let _ = h.commands();

    h.click_label("Facecam");
    let ui = h.app().global::<FacecamUi>();
    assert!(ui.get_on());
    assert!(ui.get_panel_open(), "the first time, the panel opens");
    let cmds = h.commands();
    assert!(cmds
        .iter()
        .any(|c| matches!(c, Command::SetFacecam { on: true })));
    assert!(
        cmds.iter()
            .any(|c| matches!(c, Command::SetCameraPreview { open: true })),
        "the panel shows the picture: {cmds:?}"
    );

    // The panel's button is the same switch.
    h.click_label("TURN OFF");
    assert!(!h.app().global::<FacecamUi>().get_on());
    let cmds = h.commands();
    assert!(cmds
        .iter()
        .any(|c| matches!(c, Command::SetFacecam { on: false })));

    // Close the panel: the picture stops, the camera has no use.
    close_panel(&mut h);
    let cmds = h.commands();
    assert!(cmds
        .iter()
        .any(|c| matches!(c, Command::SetCameraPreview { open: false })));

    // The second time the switch goes on, no panel.
    open_stream_menu(&mut h);
    h.pump();
    h.click_label("Facecam");
    let ui = h.app().global::<FacecamUi>();
    assert!(ui.get_on());
    assert!(!ui.get_panel_open(), "only the first time");
    let cmds = h.commands();
    assert!(
        !cmds
            .iter()
            .any(|c| matches!(c, Command::SetCameraPreview { open: true })),
        "no preview with no panel: {cmds:?}"
    );
}

/// With no camera the switch is dead: nothing turns Facecam on.
#[test]
fn with_no_camera_nothing_turns_facecam_on() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    h.emit(Event::CamerasListed { cameras: vec![] });
    open_stream_menu(&mut h);
    h.pump();
    let _ = h.commands();

    assert!(h.controls_labelled("Facecam").is_empty());
    h.app().global::<FacecamUi>().invoke_toggled(true);
    h.pump();
    assert!(!h.app().global::<FacecamUi>().get_on());
    assert!(facecam_commands(&h.commands())
        .iter()
        .all(|c| !matches!(c, Command::SetFacecam { on: true })));
}

/// SET UP opens the panel in the place of the menu. The spot and the size
/// go to the core and are kept for the game.
#[test]
fn the_panel_sets_the_place_and_keeps_it_per_game() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    one_camera(&mut h);
    h.emit(game_detected("game-a", "Night Stones", now_ms() - 60_000));
    let _ = h.commands();

    open_stream_menu(&mut h);
    h.pump();
    h.click_label("SET UP");
    assert!(h.app().global::<FacecamUi>().get_panel_open());
    assert!(
        ElementHandle::find_by_element_type_name(h.app(), "StreamSourceMenu")
            .next()
            .is_none(),
        "the panel takes the menu's place"
    );
    let _ = h.commands();

    // A new game starts top right, medium.
    let ui = h.app().global::<FacecamUi>();
    assert_eq!((ui.get_spot(), ui.get_size()), (0, 1));

    h.click_label("Bottom left");
    h.click_label("Large");
    let ui = h.app().global::<FacecamUi>();
    assert_eq!((ui.get_spot(), ui.get_size()), (4, 2));
    let cmds = h.commands();
    assert!(
        cmds.iter()
            .any(|c| matches!(c, Command::SetFacecamPlace { spot: 4, size: 2 })),
        "the place goes to the core: {cmds:?}"
    );
    assert_eq!(
        h.settings().borrow().camera_places.get("game-a").copied(),
        Some(CameraPlace { spot: 4, size: 2 })
    );

    // Another game has its own place: the start one.
    h.emit(game_detected("game-b", "Other Game", now_ms() - 30_000));
    let ui = h.app().global::<FacecamUi>();
    assert_eq!((ui.get_spot(), ui.get_size()), (0, 1));
    assert!(h
        .commands()
        .iter()
        .any(|c| matches!(c, Command::SetFacecamPlace { spot: 0, size: 1 })));

    // Back in the first game: its place is back.
    h.emit(game_detected("game-a", "Night Stones", now_ms()));
    let ui = h.app().global::<FacecamUi>();
    assert_eq!((ui.get_spot(), ui.get_size()), (4, 2));
}

/// The chosen camera is saved and used at the next start. A saved camera
/// that is unplugged gives way to the first one.
#[test]
fn the_chosen_camera_is_kept_and_an_unplugged_one_gives_way() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    let two = vec![
        CameraDevice {
            id: "cam-a".into(),
            name: "Front".into(),
        },
        CameraDevice {
            id: "cam-b".into(),
            name: "Desk".into(),
        },
    ];
    h.emit(Event::CamerasListed {
        cameras: two.clone(),
    });
    assert_eq!(
        h.app().global::<FacecamUi>().get_device_name().as_str(),
        "Front"
    );

    h.app()
        .global::<FacecamUi>()
        .invoke_device_selected("cam-b".into());
    h.pump();
    assert_eq!(
        h.app().global::<FacecamUi>().get_device_name().as_str(),
        "Desk"
    );
    assert!(h
        .commands()
        .iter()
        .any(|c| matches!(c, Command::SetCameraDevice { id } if id == "cam-b")));
    assert_eq!(h.settings().borrow().camera_device, "cam-b");

    // The next start tells the core the saved camera, and uses it.
    let mut h2 = h.restart();
    h2.app().global::<FacecamUi>().set_supported(true);
    h2.pump();
    assert!(h2
        .commands()
        .iter()
        .any(|c| matches!(c, Command::SetCameraDevice { id } if id == "cam-b")));
    h2.emit(Event::CamerasListed {
        cameras: two.clone(),
    });
    assert_eq!(
        h2.app().global::<FacecamUi>().get_device_name().as_str(),
        "Desk"
    );

    // The desk camera is unplugged: the first one is in use.
    h2.emit(Event::CamerasListed {
        cameras: vec![two[0].clone()],
    });
    assert_eq!(
        h2.app().global::<FacecamUi>().get_device_name().as_str(),
        "Front"
    );
}

/// "Follow my head" is on until the user turns it off. The switch is in the
/// panel and in Settings, and the choice is kept over a restart.
#[test]
fn follow_my_head_is_on_by_default_and_the_choice_is_kept() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    one_camera(&mut h);
    h.pump();
    let follow_cmds = |cmds: &[Command]| -> Vec<bool> {
        cmds.iter()
            .filter_map(|c| match c {
                Command::SetCameraFollowHead { follow } => Some(*follow),
                _ => None,
            })
            .collect()
    };
    assert!(h.app().global::<FacecamUi>().get_follow_head());
    assert!(h.settings().borrow().camera_follow_head);

    // The panel's switch.
    open_stream_menu(&mut h);
    h.click_label("SET UP");
    let _ = h.commands();
    h.click_label("Follow my head");
    assert!(!h.app().global::<FacecamUi>().get_follow_head());
    assert_eq!(follow_cmds(&h.commands()), vec![false]);
    assert!(!h.settings().borrow().camera_follow_head);
    close_panel(&mut h);

    // The next start: still off, and the core is told.
    let mut h2 = h.restart();
    h2.app().global::<FacecamUi>().set_supported(true);
    h2.pump();
    assert!(!h2.app().global::<FacecamUi>().get_follow_head());
    assert_eq!(follow_cmds(&h2.commands()), vec![false]);

    // The switch in Settings is the same switch (its row is far down the
    // tab, off the test window): it turns head following on again.
    h2.app().set_settings_active_tab(2);
    h2.app().set_settings_open(true);
    h2.pump();
    let _ = h2.commands();
    h2.app().global::<FacecamUi>().invoke_follow_toggled(true);
    h2.pump();
    assert!(h2.app().global::<FacecamUi>().get_follow_head());
    assert_eq!(follow_cmds(&h2.commands()), vec![true]);
    assert!(h2.settings().borrow().camera_follow_head);
}

/// The red pip of the camera mark shows only while the camera is open and
/// its picture goes out: Facecam on, a hosted stream, not paused.
#[test]
fn the_pip_shows_only_while_the_camera_picture_goes_out() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    one_camera(&mut h);
    h.emit(game_detected("game-a", "Night Stones", now_ms() - 60_000));
    let marks =
        |h: &Harness| ElementHandle::find_by_element_type_name(h.app(), "CameraMark").count();
    let pips = |h: &Harness| {
        ElementHandle::find_by_element_type_name(h.app(), "CameraMark")
            .next()
            .map(|m| {
                // The pip is the only child with a radius: two nested
                // rectangles under the mark's image.
                let (pos, size) = (m.absolute_position(), m.size());
                ElementHandle::find_by_element_type_name(h.app(), "Rectangle")
                    .filter(|r| {
                        let (p, s) = (r.absolute_position(), r.size());
                        s.width == 8.0
                            && s.height == 8.0
                            && p.x >= pos.x
                            && p.x <= pos.x + size.width
                            && p.y >= pos.y - 4.0
                            && p.y <= pos.y + size.height
                    })
                    .count()
            })
            .unwrap_or(0)
    };

    assert_eq!(marks(&h), 0, "Facecam off: no mark");

    h.app().global::<FacecamUi>().invoke_toggled(true);
    close_panel(&mut h);
    h.pump();
    assert_eq!(marks(&h), 1, "Facecam on: the mark");
    assert_eq!(pips(&h), 0, "no stream: no pip");

    h.emit(Event::StreamStarting {
        crew_id: "crew-1".into(),
    });
    h.emit(Event::StreamStarted {
        crew_id: "crew-1".into(),
        session_id: "s1".into(),
        mode: "process".into(),
    });
    assert_eq!(pips(&h), 0, "the camera is not open yet");
    h.emit(Event::CameraStatusChanged {
        status: CameraStatus::Open,
    });
    assert_eq!(pips(&h), 1, "live with the camera open");

    h.emit(Event::StreamHostPaused { paused: true });
    assert_eq!(pips(&h), 0, "paused: no camera picture goes out");
    h.emit(Event::StreamHostPaused { paused: false });
    assert_eq!(pips(&h), 1);

    // The camera is unplugged: the stream goes on, the mark shows the fault.
    h.emit(Event::CameraStatusChanged {
        status: CameraStatus::Failed,
    });
    assert_eq!(pips(&h), 0);
    assert!(
        h.app().get_is_hosting(),
        "a camera fault never stops a stream"
    );
    assert!(h.app().global::<FacecamUi>().invoke_fault());
}

/// While you host, the caret stays beside END STREAM and opens the Facecam
/// row alone, so the camera can go off without an end of the stream.
#[test]
fn while_live_the_caret_opens_the_facecam_row_alone() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    one_camera(&mut h);
    h.emit(game_detected("game-a", "Night Stones", now_ms() - 60_000));
    h.app().global::<FacecamUi>().invoke_toggled(true);
    close_panel(&mut h);
    h.emit(Event::StreamStarting {
        crew_id: "crew-1".into(),
    });
    h.emit(Event::StreamStarted {
        crew_id: "crew-1".into(),
        session_id: "s1".into(),
        mode: "process".into(),
    });
    let _ = h.commands();

    assert!(!h.controls_labelled("END STREAM").is_empty());
    h.click_label("Stream options");
    assert!(h.app().get_source_menu_open());
    assert!(
        h.controls_labelled("Pick a window").is_empty(),
        "no source to pick while live"
    );
    assert!(h.controls_labelled("Whole screen").is_empty());

    h.click_label("Facecam");
    assert!(!h.app().global::<FacecamUi>().get_on());
    assert!(h
        .commands()
        .iter()
        .any(|c| matches!(c, Command::SetFacecam { on: false })));
    assert!(h.app().get_is_hosting(), "the stream goes on");
}

/// The CAMERA section of Settings shows the picture only while Facecam is
/// on: opening Settings never turns a camera on by itself.
#[test]
fn settings_shows_the_camera_only_while_facecam_is_on() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    one_camera(&mut h);

    h.app().set_settings_active_tab(2);
    h.app().set_settings_open(true);
    h.pump();
    let cmds = h.commands();
    assert!(
        cmds.iter().any(|c| matches!(c, Command::ListCameras)),
        "the section reads the cameras: {cmds:?}"
    );
    assert!(
        !cmds
            .iter()
            .any(|c| matches!(c, Command::SetCameraPreview { open: true })),
        "Facecam is off: no camera opens: {cmds:?}"
    );

    h.app().global::<FacecamUi>().invoke_toggled(true);
    close_panel(&mut h);
    h.pump();
    assert!(h
        .commands()
        .iter()
        .any(|c| matches!(c, Command::SetCameraPreview { open: true })));

    h.app().set_settings_open(false);
    h.pump();
    assert!(h
        .commands()
        .iter()
        .any(|c| matches!(c, Command::SetCameraPreview { open: false })));
}

/// A stream that the stream key starts with Facecam on says that the
/// camera is on: the user is in the game and sees no bar.
#[test]
fn a_stream_key_start_with_facecam_on_says_the_camera_is_on() {
    let mut h = Harness::new();
    stream_key_ready(&mut h);
    h.app().global::<FacecamUi>().set_supported(true);
    one_camera(&mut h);
    h.app().global::<FacecamUi>().invoke_toggled(true);
    close_panel(&mut h);
    h.pump();
    let notices = record_stream_key_notices(&h);
    let _ = crate::game_clip::take_toasts();

    crate::stream_key::stream_key_pressed(h.ctx());
    h.emit(Event::StreamStarting {
        crew_id: "crew-1".into(),
    });
    h.emit(Event::StreamStarted {
        crew_id: "crew-1".into(),
        session_id: "s1".into(),
        mode: "process".into(),
    });
    assert_eq!(
        *notices.borrow(),
        vec!["You are live. Camera is on".to_string()]
    );
    assert_eq!(
        crate::game_clip::take_toasts(),
        vec!["You are live. Camera is on".to_string()]
    );
}

/// macOS, the camera not allowed yet: the switch stays off and opens the
/// panel, the panel has the Camera row with ALLOW in place of the picture,
/// and ALLOW is the one thing that asks. With the answer "yes" the row goes
/// and the switch works.
#[test]
fn with_no_camera_permission_the_panel_asks_and_nothing_else_does() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    one_camera(&mut h);
    h.emit(Event::CameraPermissionChanged { allowed: false });
    open_stream_menu(&mut h);
    h.pump();
    let _ = h.commands();
    assert!(h.app().global::<FacecamUi>().get_need_permission());
    assert!(
        h.controls_labelled("ALLOW").is_empty(),
        "the menu has no ALLOW: the panel and Settings ask"
    );

    // The switch: off, the panel opens, and nothing asked for the camera.
    h.click_label("Facecam");
    let ui = h.app().global::<FacecamUi>();
    assert!(!ui.get_on(), "no permission: the switch stays off");
    assert!(
        ui.get_panel_open(),
        "the panel opens: it has the Camera row"
    );
    let cmds = h.commands();
    assert!(
        !cmds
            .iter()
            .any(|c| matches!(c, Command::SetFacecam { on: true })),
        "{cmds:?}"
    );
    assert!(
        !cmds
            .iter()
            .any(|c| matches!(c, Command::RequestCameraPermission)),
        "the switch never asks: {cmds:?}"
    );
    assert_eq!(h.controls_labelled("ALLOW").len(), 1, "the Camera row");
    assert!(
        h.controls_labelled("TURN ON").is_empty(),
        "ALLOW is the step, not TURN ON"
    );

    // ALLOW asks.
    h.click_label("ALLOW");
    assert!(h
        .commands()
        .iter()
        .any(|c| matches!(c, Command::RequestCameraPermission)));

    // The user said yes: the row goes, TURN ON is back and works.
    h.emit(Event::CameraPermissionChanged { allowed: true });
    assert!(!h.app().global::<FacecamUi>().get_need_permission());
    assert!(h.controls_labelled("ALLOW").is_empty());
    h.click_label("TURN ON");
    assert!(h.app().global::<FacecamUi>().get_on());
    assert!(h
        .commands()
        .iter()
        .any(|c| matches!(c, Command::SetFacecam { on: true })));
}

/// The permission goes away while Facecam is on (the user turned m3llo off
/// in System Settings, or the stream started and the camera was refused):
/// the switch goes off, so the pill never shows a camera that is not there.
#[test]
fn a_camera_that_is_refused_turns_facecam_off() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    one_camera(&mut h);
    h.app().global::<FacecamUi>().invoke_toggled(true);
    close_panel(&mut h);
    h.pump();
    let _ = h.commands();
    assert!(h.app().global::<FacecamUi>().get_on());

    h.emit(Event::CameraPermissionChanged { allowed: false });
    let ui = h.app().global::<FacecamUi>();
    assert!(!ui.get_on());
    assert!(ui.get_need_permission());
    assert!(h
        .commands()
        .iter()
        .any(|c| matches!(c, Command::SetFacecam { on: false })));
}

/// Settings gets the camera permission with the list of cameras, with
/// Facecam off too, and its Camera row asks through the same callback as
/// the panel's. (The row is under the fold of the tab: the harness clicks
/// only what is on screen, so the callback is invoked here. The row itself
/// is checked in the render `PreviewAudioCameraNoPermission`.)
#[test]
fn settings_gets_the_camera_permission_and_its_row_asks() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    one_camera(&mut h);
    h.app().set_settings_active_tab(2);
    h.app().set_settings_open(true);
    h.pump();
    assert!(!h.app().global::<FacecamUi>().get_need_permission());

    h.emit(Event::CameraPermissionChanged { allowed: false });
    assert!(h.app().global::<FacecamUi>().get_need_permission());
    let cmds = h.commands();
    assert!(
        !cmds
            .iter()
            .any(|c| matches!(c, Command::RequestCameraPermission)),
        "opening Settings never asks: {cmds:?}"
    );
    h.app().global::<FacecamUi>().invoke_allow_camera();
    h.pump();
    assert!(h
        .commands()
        .iter()
        .any(|c| matches!(c, Command::RequestCameraPermission)));
}

/// Turn the wheel down over the middle of the window, to the end of the
/// Settings tab: the CAMERA section is its last one.
fn wheel_to_the_camera_section(h: &mut Harness) {
    let size = h.app().window().size();
    h.app()
        .window()
        .dispatch_event(slint::platform::WindowEvent::PointerScrolled {
            position: slint::LogicalPosition::new(
                size.width as f32 / 2.0,
                size.height as f32 / 2.0,
            ),
            delta_x: 0.0,
            delta_y: -4000.0,
        });
    h.pump();
}

/// The test button of the CAMERA section, when it is on screen. The
/// microphone test of the same tab has the same words: the camera's button
/// is the one under the picture of the section.
fn camera_test_button(h: &Harness) -> Option<ElementHandle> {
    let stage = ElementHandle::find_by_element_type_name(h.app(), "CameraStage").next()?;
    let top = stage.absolute_position().y;
    ["Start Test", "Stop Testing"]
        .iter()
        .flat_map(|label| h.controls_labelled(label))
        .find(|c| c.absolute_position().y > top)
}

/// Settings on the AUDIO & VIDEO tab, scrolled to the CAMERA section, with
/// one camera and Facecam off.
fn settings_at_the_camera_section(h: &mut Harness) {
    facecam_ready(h);
    one_camera(h);
    h.app().set_settings_active_tab(2);
    h.app().set_settings_open(true);
    h.pump();
    wheel_to_the_camera_section(h);
}

fn preview_commands(cmds: &[Command]) -> Vec<bool> {
    cmds.iter()
        .filter_map(|c| match c {
            Command::SetCameraPreview { open } => Some(*open),
            _ => None,
        })
        .collect()
}

/// ★ The camera never opens because Settings opens, or because its tab or
/// its CAMERA section comes into view. Only Start Test opens it, and Stop
/// Testing closes it. The test never touches the Facecam switch.
#[test]
fn the_camera_test_of_settings_starts_with_a_press_only() {
    let mut h = Harness::new();
    facecam_ready(&mut h);
    one_camera(&mut h);

    // Settings opens on another tab, then the tab, then the section.
    h.app().set_settings_active_tab(0);
    h.app().set_settings_open(true);
    h.pump();
    h.app().set_settings_active_tab(2);
    h.pump();
    wheel_to_the_camera_section(&mut h);
    let cmds = h.commands();
    assert!(
        preview_commands(&cmds).is_empty(),
        "nothing opens a camera before a press: {cmds:?}"
    );
    assert!(!h.app().global::<FacecamUi>().get_settings_test());

    let button = camera_test_button(&h).expect("the section has its test button");
    assert_eq!(button.accessible_label().as_deref(), Some("Start Test"));
    button.mock_single_click(slint::platform::PointerEventButton::Left);
    h.pump();
    let cmds = h.commands();
    assert_eq!(preview_commands(&cmds), [true], "Start Test: {cmds:?}");
    assert!(h.app().global::<FacecamUi>().get_settings_test());
    assert!(
        !cmds.iter().any(|c| matches!(c, Command::SetFacecam { .. }))
            && !h.app().global::<FacecamUi>().get_on(),
        "the test never changes the switch: {cmds:?}"
    );

    let button = camera_test_button(&h).expect("the button stays while the test runs");
    assert_eq!(button.accessible_label().as_deref(), Some("Stop Testing"));
    button.mock_single_click(slint::platform::PointerEventButton::Left);
    h.pump();
    let cmds = h.commands();
    assert_eq!(preview_commands(&cmds), [false], "Stop Testing: {cmds:?}");
    assert!(!h.app().global::<FacecamUi>().get_settings_test());
    assert!(!cmds.iter().any(|c| matches!(c, Command::SetFacecam { .. })));
}

/// The test ends by itself when the user leaves the tab and when Settings
/// closes. It does not come back when the tab comes back.
#[test]
fn the_camera_test_ends_when_its_section_leaves_the_screen() {
    for leave in ["another tab", "Settings closed"] {
        let mut h = Harness::new();
        settings_at_the_camera_section(&mut h);
        let _ = h.commands();
        h.app().global::<FacecamUi>().invoke_settings_test_toggled();
        h.pump();
        assert_eq!(preview_commands(&h.commands()), [true], "{leave}");

        if leave == "another tab" {
            h.app().set_settings_active_tab(0);
        } else {
            h.app().set_settings_open(false);
        }
        h.pump();
        let cmds = h.commands();
        assert_eq!(
            preview_commands(&cmds),
            [false],
            "{leave}: the camera closes: {cmds:?}"
        );
        assert!(
            !h.app().global::<FacecamUi>().get_settings_test(),
            "{leave}"
        );

        // Back on the section: no camera without a new press.
        h.app().set_settings_open(true);
        h.app().set_settings_active_tab(2);
        h.pump();
        h.pump();
        let cmds = h.commands();
        assert!(
            preview_commands(&cmds).is_empty(),
            "{leave}: the test does not come back: {cmds:?}"
        );
    }
}

/// The test ends when a stream starts, it never puts the camera into the
/// stream, and no test starts while a stream is hosted.
#[test]
fn the_camera_test_ends_when_a_stream_starts() {
    let mut h = Harness::new();
    settings_at_the_camera_section(&mut h);
    let _ = h.commands();
    h.app().global::<FacecamUi>().invoke_settings_test_toggled();
    h.pump();
    assert_eq!(preview_commands(&h.commands()), [true]);

    h.app().set_is_hosting(true);
    h.pump();
    let cmds = h.commands();
    assert_eq!(
        preview_commands(&cmds),
        [false],
        "the camera closes: {cmds:?}"
    );
    assert!(!h.app().global::<FacecamUi>().get_settings_test());
    assert!(
        !cmds.iter().any(|c| matches!(c, Command::SetFacecam { .. }))
            && !h.app().global::<FacecamUi>().get_on(),
        "the stream gets no camera from a test: {cmds:?}"
    );

    // While the stream is hosted there is no test button, and a press that
    // comes anyway does nothing.
    assert!(camera_test_button(&h).is_none(), "no button while live");
    h.app().global::<FacecamUi>().invoke_settings_test_toggled();
    h.pump();
    assert!(preview_commands(&h.commands()).is_empty());
    assert!(!h.app().global::<FacecamUi>().get_settings_test());
}

/// The button shows only when a test can run: Facecam off, a camera, and
/// the camera allowed. With Facecam on the section shows the picture as
/// before, with no button.
#[test]
fn the_camera_test_button_shows_only_when_a_test_can_run() {
    // Facecam off, one camera, allowed: the button.
    let mut h = Harness::new();
    settings_at_the_camera_section(&mut h);
    assert!(camera_test_button(&h).is_some());

    // macOS, the camera not allowed: the Camera row with ALLOW, no button.
    h.emit(Event::CameraPermissionChanged { allowed: false });
    h.pump();
    wheel_to_the_camera_section(&mut h);
    assert!(camera_test_button(&h).is_none(), "not allowed: no button");
    h.emit(Event::CameraPermissionChanged { allowed: true });
    h.pump();
    wheel_to_the_camera_section(&mut h);
    assert!(
        camera_test_button(&h).is_some(),
        "allowed again: the button"
    );

    // No camera: no button.
    h.emit(Event::CamerasListed { cameras: vec![] });
    h.pump();
    wheel_to_the_camera_section(&mut h);
    assert!(camera_test_button(&h).is_none(), "no camera: no button");

    // Facecam on: the picture, no button.
    let mut h = Harness::new();
    settings_at_the_camera_section(&mut h);
    let _ = h.commands();
    h.app().global::<FacecamUi>().invoke_toggled(true);
    close_panel(&mut h);
    h.pump();
    wheel_to_the_camera_section(&mut h);
    assert!(preview_commands(&h.commands()).contains(&true));
    assert!(camera_test_button(&h).is_none(), "Facecam on: no button");
}

/// A running test ends when its camera goes away, and when Facecam goes on:
/// from there the preview follows the switch and the camera stays open.
#[test]
fn the_camera_test_gives_way_to_the_switch_and_to_a_lost_camera() {
    let mut h = Harness::new();
    settings_at_the_camera_section(&mut h);
    let _ = h.commands();
    h.app().global::<FacecamUi>().invoke_settings_test_toggled();
    h.pump();
    assert_eq!(preview_commands(&h.commands()), [true]);

    h.app().global::<FacecamUi>().invoke_toggled(true);
    close_panel(&mut h);
    h.pump();
    assert!(
        !h.app().global::<FacecamUi>().get_settings_test(),
        "the switch ends the test"
    );
    assert!(
        !preview_commands(&h.commands()).contains(&false),
        "the camera stays open: Facecam is on and its section is on screen"
    );

    let mut h = Harness::new();
    settings_at_the_camera_section(&mut h);
    let _ = h.commands();
    h.app().global::<FacecamUi>().invoke_settings_test_toggled();
    h.pump();
    assert_eq!(preview_commands(&h.commands()), [true]);
    h.emit(Event::CamerasListed { cameras: vec![] });
    h.pump();
    assert!(
        !h.app().global::<FacecamUi>().get_settings_test(),
        "no camera, no test"
    );
    assert_eq!(preview_commands(&h.commands()), [false]);
}
