//! The UI in a short window (#307).
//!
//! A 1280 x 720 screen leaves a window about 641 px of height: the screen,
//! less the taskbar (48 px) and the title bar (31 px). The window minimum was
//! 768 px and onboarding step 2 needed about 800 px, or about 860 px on the
//! invite path. Continue was below the screen edge, and the window could not
//! shrink. A 1080p laptop at 125 % or 150 % scaling has the same screen in
//! logical pixels.
//!
//! The headless backend has a scale factor of 1, so a physical size here is a
//! logical size.

use super::*;

/// The window of a 1280 x 720 screen: maximized, with a taskbar.
const SCREEN_720: (u32, u32) = (1280, 641);

/// Taskbar, title bar and the resize border of a window that is not
/// maximized, at 100 % scaling on Windows 11.
const WINDOW_CHROME: u32 = 48 + 31 + 8;

/// `min-width` and `min-height` of `MainWindow`, read from `main.slint`.
fn window_minimum() -> (u32, u32) {
    let src = include_str!("../../ui/main.slint");
    let start = src
        .find("export component MainWindow inherits Window {")
        .expect("main.slint declares MainWindow");
    let body = &src[start..];
    let read = |name: &str| -> u32 {
        let key = format!("\n    {name}: ");
        let at = body
            .find(&key)
            .unwrap_or_else(|| panic!("MainWindow sets {name}"))
            + key.len();
        let end = body[at..].find("px;").expect("the value is in px");
        body[at..at + end]
            .parse()
            .expect("the value is a whole number")
    };
    (read("min-width"), read("min-height"))
}

fn bottom(e: &ElementHandle) -> f32 {
    e.absolute_position().y + e.size().height
}

/// Onboarding step 2 in a window of this size. `invite` is the path of a
/// fresh install that an invite link opened: it has a Back link and the row
/// of the crew that the user joins.
fn step_two(size: (u32, u32), invite: bool) -> Harness {
    let h = Harness::new();
    h.app()
        .window()
        .set_size(slint::PhysicalSize::new(size.0, size.1));
    if invite {
        h.app().set_onboarding_invite_path(true);
        h.app().set_onboarding_invite_crew_name("Night Owls".into());
        h.app().set_onboarding_invite_crew_initials("NO".into());
    }
    h.app().set_onboarding_step(2);
    h
}

/// The sizes that step 2 must fit, for a path.
fn short_windows() -> [(u32, u32); 3] {
    [SCREEN_720, window_minimum(), (1024, 768)]
}

/// ★ Regression (#307): the window can be as short as a 720 px screen needs.
#[test]
fn the_window_minimum_fits_a_720px_screen() {
    let (width, height) = window_minimum();
    assert!(
        height + WINDOW_CHROME <= 720,
        "a window of {height} px plus {WINDOW_CHROME} px of taskbar and frame is taller than a \
         720 px screen, so its bottom edge is out of reach"
    );
    assert!(
        width <= 1280,
        "the minimum width {width} fits a 1280 px screen"
    );
}

/// ★ Regression (#307): Continue is the only way out of step 2.
#[test]
fn step_two_shows_continue_in_a_short_window() {
    for invite in [false, true] {
        for size in short_windows() {
            let h = step_two(size, invite);
            let buttons = h.controls_labelled("Continue");
            assert_eq!(
                buttons.len(),
                1,
                "one Continue at {size:?}, invite {invite}"
            );
            let edge = size.1 as f32;
            assert!(
                buttons[0].absolute_position().y >= 0.0 && bottom(&buttons[0]) <= edge,
                "Continue ends at {} in a window of {edge} px ({size:?}, invite {invite}): the \
                 user cannot reach it",
                bottom(&buttons[0])
            );
        }
    }
}

/// The left column ends with the two lines about what the switch shares.
/// They are consent copy, so they must be readable in a short window too.
#[test]
fn step_two_shows_the_consent_lines_in_a_short_window() {
    let last_line = "m3llo starts with your PC and keeps track of your sessions.";
    for invite in [false, true] {
        for size in short_windows() {
            let h = step_two(size, invite);
            let lines: Vec<_> =
                ElementHandle::find_by_accessible_label(h.app(), last_line).collect();
            assert_eq!(
                lines.len(),
                1,
                "the line is there at {size:?}, invite {invite}"
            );
            assert!(
                bottom(&lines[0]) <= size.1 as f32,
                "the last line ends at {} in a window of {} px ({size:?}, invite {invite})",
                bottom(&lines[0]),
                size.1
            );
        }
    }
}

/// The nickname field and Continue are in different columns. Continue must
/// not cover the field or the switch when the layout gets tighter.
#[test]
fn continue_does_not_cover_the_left_column_in_a_short_window() {
    for invite in [false, true] {
        for size in short_windows() {
            let h = step_two(size, invite);
            let button = &h.controls_labelled("Continue")[0];
            for label in ["CREW NICKNAME", "Show crew what I play"] {
                for control in h.controls_labelled(label) {
                    let right = control.absolute_position().x + control.size().width;
                    assert!(
                        right <= button.absolute_position().x,
                        "{label} ends at x {right}, Continue starts at x {} ({size:?}, invite \
                         {invite})",
                        button.absolute_position().x
                    );
                }
            }
        }
    }
}

/// On the invite path a Back link sits above the step indicator. A smaller
/// top margin must not put one on the other.
#[test]
fn the_back_link_stays_above_the_step_indicator_in_a_short_window() {
    for size in short_windows() {
        let h = step_two(size, true);
        let back = h.controls_labelled("Back");
        assert_eq!(back.len(), 1, "one Back link at {size:?}");
        let indicator: Vec<_> =
            ElementHandle::find_by_element_type_name(h.app(), "StepIndicator").collect();
        assert_eq!(indicator.len(), 1, "one step indicator at {size:?}");
        assert!(
            back[0].absolute_position().y >= 0.0
                && bottom(&back[0]) <= indicator[0].absolute_position().y,
            "Back ends at {}, the step indicator starts at {} ({size:?})",
            bottom(&back[0]),
            indicator[0].absolute_position().y
        );
    }
}

/// A tall window keeps the layout it had: Continue is 40 px from the bottom
/// edge and 140 px from the right edge.
#[test]
fn step_two_in_a_tall_window_keeps_its_layout() {
    for invite in [false, true] {
        let h = step_two((1440, 900), invite);
        let button = &h.controls_labelled("Continue")[0];
        assert_eq!(button.size().height, 52.0);
        assert_eq!(bottom(button), 900.0 - 40.0, "invite {invite}");
        assert_eq!(
            button.absolute_position().x + button.size().width,
            1440.0 - 140.0,
            "invite {invite}"
        );
        let indicator: Vec<_> =
            ElementHandle::find_by_element_type_name(h.app(), "StepIndicator").collect();
        assert_eq!(indicator[0].absolute_position().y, 80.0, "invite {invite}");
    }
}

/// ★ Regression (#307): the settings dialog had a fixed height of 680 px. In
/// a shorter window its title bar and its Close button were outside.
#[test]
fn the_settings_dialog_stays_inside_a_short_window() {
    for size in [SCREEN_720, window_minimum()] {
        let mut h = Harness::new();
        logged_in_app(&mut h);
        h.app()
            .window()
            .set_size(slint::PhysicalSize::new(size.0, size.1));
        h.app().set_settings_open(true);
        h.pump();

        let close = h.controls_labelled("Close");
        assert_eq!(
            close.len(),
            2,
            "the X in the title bar and Close in the footer"
        );
        for control in &close {
            assert!(
                control.absolute_position().y >= 0.0 && bottom(control) <= size.1 as f32,
                "a Close control spans {} to {} in a window of {} px",
                control.absolute_position().y,
                bottom(control),
                size.1
            );
        }
    }
}

/// The crew settings dialog had a fixed height of 600 px.
#[test]
fn the_crew_settings_dialog_stays_inside_a_short_window() {
    let size = window_minimum();
    let mut h = Harness::new();
    logged_in_app(&mut h);
    h.app()
        .window()
        .set_size(slint::PhysicalSize::new(size.0, size.1));
    h.app().set_crew_settings_open(true);
    h.pump();

    let close = h.controls_labelled("Close");
    assert_eq!(
        close.len(),
        2,
        "the X in the title bar and Close in the footer"
    );
    for control in &close {
        // The dialog keeps 24 px to the window edge. Its X is 16 px below
        // its own top edge, so an X above 24 px means no margin.
        assert!(
            control.absolute_position().y >= 24.0 && bottom(control) <= size.1 as f32 - 24.0,
            "a control spans {} to {} in a window of {} px",
            control.absolute_position().y,
            bottom(control),
            size.1
        );
    }
}

/// ★ Regression (#307): "Create your own crew" on step 1 opens this dialog.
/// It is about 670 px high, so in a short window its X and its buttons were
/// outside, and onboarding could not go on.
#[test]
fn the_new_crew_dialog_stays_inside_a_short_window() {
    for onboarding in [true, false] {
        for size in [SCREEN_720, window_minimum()] {
            let mut h = Harness::new();
            let confirm = if onboarding {
                h.app().set_onboarding_step(1);
                "Save & Continue"
            } else {
                logged_in_app(&mut h);
                "Establish Crew"
            };
            h.app()
                .window()
                .set_size(slint::PhysicalSize::new(size.0, size.1));
            h.app().set_new_crew_open(true);
            h.pump();

            for label in ["Close", "Cancel", confirm] {
                let controls = h.controls_labelled(label);
                assert_eq!(controls.len(), 1, "one {label} at {size:?}");
                assert!(
                    controls[0].absolute_position().y >= 0.0
                        && bottom(&controls[0]) <= size.1 as f32,
                    "{label} spans {} to {} in a window of {} px (onboarding {onboarding})",
                    controls[0].absolute_position().y,
                    bottom(&controls[0]),
                    size.1
                );
            }
        }
    }
}

/// Step 3 with its email form open ends with "Link account". The form is
/// taller than the six sign-in buttons that it replaces.
#[test]
fn step_three_shows_the_email_form_buttons_in_a_short_window() {
    for size in short_windows() {
        let mut h = Harness::new();
        h.app()
            .window()
            .set_size(slint::PhysicalSize::new(size.0, size.1));
        h.app().set_onboarding_step(3);
        for label in ["Steam", "Email + password"] {
            let button = &h.controls_labelled(label)[0];
            assert!(
                bottom(button) <= size.1 as f32,
                "{label} ends at {} in a window of {} px",
                bottom(button),
                size.1
            );
        }

        h.click_label("Email + password");
        h.pump();
        for label in ["Back", "Link account"] {
            let controls = h.controls_labelled(label);
            assert_eq!(controls.len(), 1, "one {label} at {size:?}");
            assert!(
                bottom(&controls[0]) <= size.1 as f32,
                "{label} ends at {} in a window of {} px",
                bottom(&controls[0]),
                size.1
            );
        }
    }
}

/// Step 3 shares spare height between its header and its buttons. A window
/// that has room keeps that layout: these are the places of today.
#[test]
fn step_three_in_a_window_with_room_keeps_its_layout() {
    for (size, steam_y) in [
        ((1440, 900), 526.5),
        ((1280, 800), 476.5),
        ((1024, 768), 460.5),
    ] {
        let h = Harness::new();
        h.app()
            .window()
            .set_size(slint::PhysicalSize::new(size.0, size.1));
        h.app().set_onboarding_step(3);
        let steam = &h.controls_labelled("Steam")[0];
        assert_eq!(steam.absolute_position().y, steam_y, "at {size:?}");
        let indicator: Vec<_> =
            ElementHandle::find_by_element_type_name(h.app(), "StepIndicator").collect();
        assert_eq!(indicator[0].absolute_position().y, 80.0, "at {size:?}");
    }
}

/// The sign-in panel with its email form open, in a window of this size.
fn sign_in_with_email_form(size: (u32, u32)) -> Harness {
    let mut h = Harness::new();
    h.app()
        .window()
        .set_size(slint::PhysicalSize::new(size.0, size.1));
    h.app().set_onboarding_step(1);
    h.app().set_show_sign_in(true);
    h.click_label("Email + password");
    h.pump();
    h
}

/// Turn the wheel down over the middle of the window, far enough to reach
/// the end of any screen.
fn wheel_to_the_end(h: &mut Harness, size: (u32, u32)) {
    h.app()
        .window()
        .dispatch_event(slint::platform::WindowEvent::PointerScrolled {
            position: slint::LogicalPosition::new(size.0 as f32 / 2.0, size.1 as f32 / 2.0),
            delta_x: 0.0,
            delta_y: -2000.0,
        });
    h.pump();
}

/// ★ Regression (#307): the email form of the sign-in panel is below the six
/// sign-in buttons. SIGN IN ended at 729 px, so a returning user on a 720 px
/// screen could not sign in with email.
#[test]
fn the_sign_in_email_form_shows_its_button_on_a_720px_screen() {
    let h = sign_in_with_email_form(SCREEN_720);
    let button = &h.controls_labelled("SIGN IN")[0];
    assert!(
        bottom(button) <= SCREEN_720.1 as f32,
        "SIGN IN ends at {} in a window of {} px",
        bottom(button),
        SCREEN_720.1
    );
}

/// What does not fit a shorter window is one turn of the wheel away: the
/// button at the minimum window, and the "Start as a new player" row that a
/// missing account adds.
#[test]
fn the_sign_in_panel_scrolls_to_what_a_short_window_cuts() {
    for (size, missing, label) in [
        (window_minimum(), false, "SIGN IN"),
        (window_minimum(), true, "Start as a new player"),
        (SCREEN_720, true, "Start as a new player"),
    ] {
        let mut h = sign_in_with_email_form(size);
        h.app().set_login_account_missing(missing);
        wheel_to_the_end(&mut h, size);
        let controls = h.controls_labelled(label);
        assert_eq!(controls.len(), 1, "one {label} at {size:?}");
        assert!(
            controls[0].absolute_position().y >= 0.0 && bottom(&controls[0]) <= size.1 as f32,
            "after the wheel, {label} spans {} to {} in a window of {} px",
            controls[0].absolute_position().y,
            bottom(&controls[0]),
            size.1
        );
    }
}

/// A window with room keeps the layout of the sign-in panel.
#[test]
fn the_sign_in_panel_in_a_tall_window_keeps_its_layout() {
    let h = sign_in_with_email_form((1440, 900));
    assert_eq!(h.controls_labelled("Steam")[0].absolute_position().y, 277.0);
    assert_eq!(bottom(&h.controls_labelled("SIGN IN")[0]), 729.0);
}

/// The camera panel of Facecam, open in a window of this size, with this
/// many cameras. The panel opens from SET UP in the STREAM menu.
fn camera_panel(size: (u32, u32), cameras: usize) -> Harness {
    let mut h = Harness::new();
    app_with_crew_of(&mut h, 1);
    h.app()
        .window()
        .set_size(slint::PhysicalSize::new(size.0, size.1));
    h.app().global::<crate::FacecamUi>().set_supported(true);
    h.emit(Event::CamerasListed {
        cameras: (0..cameras)
            .map(|i| mello_core::CameraDevice {
                id: format!("cam-{i}"),
                name: format!("Camera {i}"),
            })
            .collect(),
    });
    h.click_label("Stream options");
    h.click_label("SET UP");
    assert!(h.app().global::<crate::FacecamUi>().get_panel_open());
    h
}

/// The height of the control bar (`Theme.control-bar-height`). The camera
/// panel and the STREAM menu sit above it.
const CONTROL_BAR: f32 = 81.0;

/// The title of the camera panel and the controls that every state of it
/// has. Each is inside the window and above the control bar.
fn assert_camera_panel_is_in_view(h: &Harness, size: (u32, u32), what: &str) {
    let floor = size.1 as f32 - CONTROL_BAR;
    let titles: Vec<_> = ElementHandle::find_by_accessible_label(h.app(), "Facecam").collect();
    assert!(!titles.is_empty(), "the panel has its title ({what})");
    for title in &titles {
        assert!(
            title.absolute_position().y >= 0.0,
            "the title starts at {} in a window of {} px ({what})",
            title.absolute_position().y,
            size.1
        );
    }
    for label in [
        "Top left",
        "Bottom right",
        "Small",
        "Follow my head",
        "TURN ON",
    ] {
        let controls = h.controls_labelled(label);
        assert_eq!(controls.len(), 1, "one {label} ({what})");
        assert!(
            controls[0].absolute_position().y >= 0.0 && bottom(&controls[0]) <= floor,
            "{label} spans {} to {}, the room is 0 to {floor} ({what})",
            controls[0].absolute_position().y,
            bottom(&controls[0])
        );
    }
}

/// ★ Regression: the camera panel was as tall as its content, 585 px with
/// two cameras, and it stands 10 px above the control bar. The window of a
/// 720 px screen has 550 px for it, so the title was above the window edge.
#[test]
fn the_camera_panel_stays_inside_a_short_window() {
    for size in [SCREEN_720, window_minimum()] {
        for cameras in [1, 2, 5] {
            let what = format!("{size:?}, {cameras} cameras");
            let h = camera_panel(size, cameras);
            assert_camera_panel_is_in_view(&h, size, &what);

            // The picture is what gives up height. It stays 16:9.
            let stage: Vec<_> =
                ElementHandle::find_by_element_type_name(h.app(), "CameraStage").collect();
            assert_eq!(stage.len(), 1, "one picture ({what})");
            let (w, hgt) = (stage[0].size().width, stage[0].size().height);
            assert!(hgt >= 54.0, "the picture is {hgt} px high ({what})");
            assert!(
                (w / hgt - 16.0 / 9.0).abs() < 0.02,
                "the picture is {w} x {hgt} ({what})"
            );
        }
    }
}

/// The open list of cameras makes the panel taller. It must not push the
/// title out of a short window, and the first camera stays in view.
#[test]
fn the_open_camera_list_stays_inside_a_short_window() {
    for size in [SCREEN_720, window_minimum()] {
        for cameras in [2, 5] {
            let what = format!("{size:?}, {cameras} cameras, the list open");
            let mut h = camera_panel(size, cameras);
            h.click_label("Camera");
            assert_camera_panel_is_in_view(&h, size, &what);

            // "Camera 0" is the field (a text) and its row in the list.
            let rows = h.controls_labelled("Camera 0");
            assert_eq!(rows.len(), 1, "one row for the first camera ({what})");
            assert!(
                rows[0].absolute_position().y >= 0.0
                    && bottom(&rows[0]) <= h.controls_labelled("Top left")[0].absolute_position().y,
                "the first camera spans {} to {} ({what})",
                rows[0].absolute_position().y,
                bottom(&rows[0])
            );
        }
    }

    // Two cameras fit without the wheel, also at the window minimum.
    for size in [SCREEN_720, window_minimum()] {
        let mut h = camera_panel(size, 2);
        h.click_label("Camera");
        let last = &h.controls_labelled("Camera 1")[0];
        assert!(
            bottom(last) <= h.controls_labelled("Top left")[0].absolute_position().y,
            "the second camera ends at {}, the Spot row starts at {} ({size:?})",
            bottom(last),
            h.controls_labelled("Top left")[0].absolute_position().y
        );
    }
}

/// A window with room keeps the layout of the camera panel: the picture has
/// the full width of the panel, and the list is as long as its cameras.
#[test]
fn the_camera_panel_in_a_tall_window_keeps_its_layout() {
    let mut h = camera_panel((1440, 900), 5);
    let stage = ElementHandle::find_by_element_type_name(h.app(), "CameraStage")
        .next()
        .expect("the picture");
    assert_eq!(stage.size().width, 368.0);
    assert_eq!(stage.size().height, 207.0);

    h.click_label("Camera");
    let stage = ElementHandle::find_by_element_type_name(h.app(), "CameraStage")
        .next()
        .expect("the picture");
    assert_eq!(stage.size().height, 207.0, "the list takes nothing from it");
    let first = &h.controls_labelled("Camera 0")[0];
    let last = &h.controls_labelled("Camera 4")[0];
    assert_eq!(bottom(last) - first.absolute_position().y, 5.0 * 34.0);
}

/// The STREAM menu with the Facecam row stands on the control bar too. With
/// a game and a camera it has all its rows.
#[test]
fn the_stream_menu_with_the_facecam_row_stays_inside_a_short_window() {
    let size = window_minimum();
    let mut h = Harness::new();
    app_with_crew_of(&mut h, 1);
    h.app()
        .window()
        .set_size(slint::PhysicalSize::new(size.0, size.1));
    h.app().global::<crate::FacecamUi>().set_supported(true);
    h.emit(Event::CamerasListed {
        cameras: vec![mello_core::CameraDevice {
            id: "cam-a".into(),
            name: "Camera".into(),
        }],
    });
    h.emit(game_detected("game-a", "Night Stones", now_ms() - 60_000));
    h.click_label("Stream options");

    let menu = ElementHandle::find_by_element_type_name(h.app(), "StreamSourceMenu")
        .next()
        .expect("the menu is open");
    assert_eq!(menu.size().height, size.1 as f32);
    for label in ["Pick a window", "Whole screen", "SET UP", "Facecam"] {
        let controls = h.controls_labelled(label);
        assert!(!controls.is_empty(), "the menu has {label}");
        for control in &controls {
            assert!(
                control.absolute_position().y >= 0.0
                    && bottom(control) <= size.1 as f32 - CONTROL_BAR,
                "{label} spans {} to {} in a window of {} px",
                control.absolute_position().y,
                bottom(control),
                size.1
            );
        }
    }
}

/// The CAMERA section is the last one of its Settings tab. In a short
/// window the dialog is shorter, and the wheel still reaches the section.
#[test]
fn the_camera_section_of_settings_is_in_reach_in_a_short_window() {
    for size in [SCREEN_720, window_minimum()] {
        let mut h = Harness::new();
        app_with_crew_of(&mut h, 1);
        h.app()
            .window()
            .set_size(slint::PhysicalSize::new(size.0, size.1));
        h.app().global::<crate::FacecamUi>().set_supported(true);
        h.emit(Event::CamerasListed {
            cameras: vec![mello_core::CameraDevice {
                id: "cam-a".into(),
                name: "Camera".into(),
            }],
        });
        h.app().set_settings_active_tab(2);
        h.app().set_settings_open(true);
        h.pump();
        wheel_to_the_end(&mut h, size);

        let stage: Vec<_> =
            ElementHandle::find_by_element_type_name(h.app(), "CameraStage").collect();
        assert_eq!(stage.len(), 1, "one picture at {size:?}");
        let follow = h.controls_labelled("Follow my head");
        assert_eq!(follow.len(), 1, "one switch at {size:?}");
        // The dialog keeps 24 px to the window edge, and it has a footer.
        for (name, e) in [("the picture", &stage[0]), ("the switch", &follow[0])] {
            assert!(
                e.absolute_position().y >= 24.0 && bottom(e) <= size.1 as f32 - 24.0,
                "{name} spans {} to {} in a window of {} px",
                e.absolute_position().y,
                bottom(e),
                size.1
            );
        }
    }
}
