//! The cursor choice of Settings (GENERAL, APPEARANCE). A first try.
//!
//! The user picks "System" or a picture of `CursorCatalog`
//! (`ui/components/cursor_picker.slint`). The picture replaces the default
//! arrow of the main window. The hand over a button and every other built-in
//! cursor stay. The HUD and the stream popout keep the system cursor.
//!
//! Slint sets the cursor for each `TouchArea`, and about half of them ask
//! for the built-in default. So the replacement is a hook in our copy of the
//! winit backend (`third_party/i-slint-backend-winit/MELLO-BACKPORT.md`):
//! the window shows the picture each time Slint asks for the default arrow.
//!
//! A custom cursor does not follow the large-cursor setting of the OS.
//! "System" is the default for that reason.

use slint::{ComponentHandle, Model};

use crate::{CursorCatalog, MainWindow};

/// How long the start waits for the window, in tries of [`WINDOW_POLL`].
const WINDOW_TRIES: u32 = 200;
/// The time between two tries.
const WINDOW_POLL: std::time::Duration = std::time::Duration::from_millis(50);

/// A cursor picture and its click point, in pixels of the picture.
pub(crate) struct CursorPicture {
    pub image: slint::Image,
    pub hot_x: i32,
    pub hot_y: i32,
}

/// The picture of the cursor `id` (`Settings::cursor`). `None` is the system
/// cursor: for "", and for an id that this build does not have.
pub(crate) fn picture(app: &MainWindow, id: &str) -> Option<CursorPicture> {
    if id.is_empty() {
        return None;
    }
    let found = app
        .global::<CursorCatalog>()
        .get_options()
        .iter()
        .find(|option| option.id.as_str() == id);
    if found.is_none() {
        log::warn!("[cursor] unknown cursor {id:?}, the system cursor stays");
    }
    found.map(|option| CursorPicture {
        image: option.image,
        hot_x: option.hot_x,
        hot_y: option.hot_y,
    })
}

/// Shows the cursor `id` in the main window. Returns false when the window
/// has no winit backend (a headless test).
pub(crate) fn apply(app: &MainWindow, id: &str) -> bool {
    let picture = picture(app, id);
    let custom = picture.is_some();
    let applied = i_slint_backend_winit::set_default_cursor_override(
        app.window(),
        picture.map(|p| (p.image, p.hot_x, p.hot_y)),
    );
    log::info!("[cursor] cursor = {id:?} custom={custom} applied={applied}");
    applied
}

/// Shows the saved cursor when the app starts. The backend draws the picture
/// at the scale of the display, and it knows the scale only when the event
/// loop has made the window. So this waits for the window.
pub(crate) fn apply_at_start(app: &MainWindow, id: &str) {
    if !id.is_empty() {
        apply_when_the_window_exists(app.as_weak(), id.to_string(), WINDOW_TRIES);
    }
}

fn apply_when_the_window_exists(app_weak: slint::Weak<MainWindow>, id: String, tries_left: u32) {
    use i_slint_backend_winit::WinitWindowAccessor;
    slint::Timer::single_shot(WINDOW_POLL, move || {
        let Some(app) = app_weak.upgrade() else {
            return;
        };
        if app.window().has_winit_window() {
            apply(&app, &id);
        } else if tries_left > 0 {
            apply_when_the_window_exists(app_weak, id, tries_left - 1);
        } else {
            log::warn!("[cursor] no window at the start, the system cursor stays");
        }
    });
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::testkit::Harness;

    /// Every cursor of the catalogue has a picture of 32 by 32 units and a
    /// click point inside it. winit rejects a click point outside the image.
    #[test]
    fn every_cursor_of_the_catalogue_has_a_picture_and_a_click_point_inside_it() {
        let h = Harness::new();
        let options: Vec<_> = h
            .app()
            .global::<CursorCatalog>()
            .get_options()
            .iter()
            .collect();
        assert_eq!(options.len(), 10);
        for option in options {
            let id = option.id.as_str();
            let p = picture(h.app(), id).unwrap_or_else(|| panic!("{id} has no picture"));
            let size = p.image.size();
            assert_eq!((size.width, size.height), (32, 32), "{id}");
            assert!((0..32).contains(&p.hot_x), "{id} hot_x {}", p.hot_x);
            assert!((0..32).contains(&p.hot_y), "{id} hot_y {}", p.hot_y);
        }
    }

    /// "System" and an id from another build give the system cursor.
    #[test]
    fn system_and_an_unknown_id_give_the_system_cursor() {
        let h = Harness::new();
        assert!(picture(h.app(), "").is_none());
        assert!(picture(h.app(), "tool_spoon").is_none());
        assert!(picture(h.app(), "tool_wand").is_some());
    }

    /// Open Settings on the PROFILE tab, scrolled down to the Cursor row.
    fn profile_at_the_cursors(h: &mut Harness) {
        h.app().set_settings_open(true);
        h.pump();
        // The Cursor row is under the fold of the page: scroll the page with
        // the pointer on the Language row.
        let row = h.controls_labelled("Language")[0].absolute_position();
        h.app()
            .window()
            .dispatch_event(slint::platform::WindowEvent::PointerScrolled {
                position: slint::LogicalPosition::new(row.x + 10.0, row.y + 10.0),
                delta_x: 0.0,
                delta_y: -5000.0,
            });
        h.pump();
    }

    /// A press on a tile of the PROFILE tab saves that cursor and marks the
    /// tile, once a crew opens the cursors. A press on SYSTEM saves the system
    /// cursor again.
    #[test]
    fn a_press_on_a_cursor_tile_saves_the_cursor() {
        let mut h = Harness::new();
        h.app().global::<crate::CursorCatalog>().set_unlocked(true);
        profile_at_the_cursors(&mut h);

        h.click_label("WAND");
        assert_eq!(h.settings().borrow().cursor, "tool_wand");
        assert_eq!(h.app().get_settings_cursor(), "tool_wand");
        let checked = |h: &Harness, label: &str| {
            h.controls_labelled(label)
                .first()
                .and_then(|e| e.accessible_checked())
        };
        assert_eq!(checked(&h, "WAND"), Some(true));
        assert_eq!(checked(&h, "SYSTEM"), Some(false));

        h.click_label("SYSTEM");
        assert_eq!(h.settings().borrow().cursor, "");
        assert_eq!(checked(&h, "SYSTEM"), Some(true));
    }

    /// Until a crew opens the cursors, a cursor tile takes no press: System
    /// is the one choice (crew quests gift 4).
    #[test]
    fn a_locked_cursor_tile_takes_no_press() {
        let mut h = Harness::new();
        profile_at_the_cursors(&mut h);
        let wand = h.controls_labelled("WAND");
        assert!(
            wand.iter().all(|e| !e.accessible_enabled().unwrap_or(true)),
            "a locked tile is not enabled"
        );
        assert!(h.controls_labelled("SYSTEM")[0]
            .accessible_enabled()
            .unwrap_or(true));
        assert_eq!(h.settings().borrow().cursor, "");
    }

    /// Settings shows the saved cursor when it opens, and RESET TO DEFAULTS
    /// gives the system cursor back.
    #[test]
    fn settings_shows_the_saved_cursor_and_a_reset_gives_system_back() {
        let mut h = Harness::new();
        h.settings().borrow_mut().cursor = "target_a".into();
        h.app().invoke_settings_requested();
        h.pump();
        assert_eq!(h.app().get_settings_cursor(), "target_a");

        h.app().invoke_settings_reset_defaults();
        h.pump();
        assert_eq!(h.settings().borrow().cursor, "");
        assert_eq!(h.app().get_settings_cursor(), "");
    }
}
