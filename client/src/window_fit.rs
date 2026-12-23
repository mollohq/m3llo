//! The first window fits the screen (#307).
//!
//! `MainWindow` asks for 1440 x 900. Windows does not make a window smaller
//! because the screen is small: on a 1280 x 720 screen the window opened
//! larger than the screen, with its bottom edge behind the taskbar. Onboarding
//! has its Continue button on that edge.
//!
//! [`place`] decides what to do with the window that the system made, and
//! [`apply_at_start`] does it once, when the window exists.

/// A rectangle on the desktop, in physical pixels.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) struct Area {
    pub x: i32,
    pub y: i32,
    pub width: i32,
    pub height: i32,
}

/// What to do with the first window.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Placement {
    /// The window is inside the work area.
    Keep,
    /// The window fits the work area, and part of it is outside. Move its
    /// top left corner here.
    MoveTo { x: i32, y: i32 },
    /// The window is larger than the work area.
    Maximize,
}

/// Where the first window goes. `window` is its outer rectangle, `work` is
/// the part of its screen that the taskbar leaves free.
pub(crate) fn place(window: Area, work: Area) -> Placement {
    if window.width > work.width || window.height > work.height {
        return Placement::Maximize;
    }
    // The window fits, so each range below has min <= max.
    let x = window.x.clamp(work.x, work.x + work.width - window.width);
    let y = window.y.clamp(work.y, work.y + work.height - window.height);
    if (x, y) == (window.x, window.y) {
        Placement::Keep
    } else {
        Placement::MoveTo { x, y }
    }
}

/// Fit the main window to its screen, once, when the system has made it.
/// Call after `show()`. Later moves and sizes are the user's.
pub fn apply_at_start(app: &crate::MainWindow) {
    use i_slint_backend_winit::winit::dpi::PhysicalPosition;
    use i_slint_backend_winit::WinitWindowAccessor;
    use slint::ComponentHandle as _;

    let weak = app.as_weak();
    let spawned = slint::spawn_local(async move {
        let Some(app) = weak.upgrade() else {
            return;
        };
        let window = match app.window().winit_window().await {
            Ok(w) => w,
            Err(e) => {
                log::warn!("[window] no native window to fit to the screen: {e}");
                return;
            }
        };
        let Some(work) = work_area(&window) else {
            log::warn!("[window] no work area, the first window stays as it is");
            return;
        };
        let size = window.outer_size();
        // Wayland does not tell a window where it is. The size check still
        // runs, from the corner of the work area.
        let position = window
            .outer_position()
            .unwrap_or(PhysicalPosition::new(work.x, work.y));
        let outer = Area {
            x: position.x,
            y: position.y,
            width: size.width as i32,
            height: size.height as i32,
        };
        let placement = place(outer, work);
        log::info!("[window] first window {outer:?}, work area {work:?}: {placement:?}");
        match placement {
            Placement::Keep => {}
            Placement::MoveTo { x, y } => window.set_outer_position(PhysicalPosition::new(x, y)),
            Placement::Maximize => app.window().set_maximized(true),
        }
    });
    if let Err(e) = spawned {
        log::warn!("[window] could not schedule the first window fit: {e}");
    }
}

/// The part of the window's screen that the taskbar leaves free.
#[cfg(target_os = "windows")]
fn work_area(window: &i_slint_backend_winit::winit::window::Window) -> Option<Area> {
    use raw_window_handle::{HasWindowHandle, RawWindowHandle};
    use windows::Win32::Foundation::HWND;
    use windows::Win32::Graphics::Gdi::{
        GetMonitorInfoW, MonitorFromWindow, MONITORINFO, MONITOR_DEFAULTTONEAREST,
    };

    let hwnd = match window.window_handle().ok()?.as_raw() {
        RawWindowHandle::Win32(h) => HWND(h.hwnd.get() as *mut _),
        _ => return None,
    };
    let mut info = MONITORINFO {
        cbSize: std::mem::size_of::<MONITORINFO>() as u32,
        ..Default::default()
    };
    // SAFETY: `hwnd` is the live main window, and `info` is a MONITORINFO
    // with its size set, as GetMonitorInfoW requires.
    let found = unsafe {
        let monitor = MonitorFromWindow(hwnd, MONITOR_DEFAULTTONEAREST);
        GetMonitorInfoW(monitor, &mut info).as_bool()
    };
    if !found {
        return None;
    }
    let work = info.rcWork;
    Some(Area {
        x: work.left,
        y: work.top,
        width: work.right - work.left,
        height: work.bottom - work.top,
    })
}

/// The window's screen. Winit has no work area on these systems, so the
/// whole screen stands in: the menu bar or a panel is not taken off.
#[cfg(not(target_os = "windows"))]
fn work_area(window: &i_slint_backend_winit::winit::window::Window) -> Option<Area> {
    let monitor = window.current_monitor()?;
    let (position, size) = (monitor.position(), monitor.size());
    Some(Area {
        x: position.x,
        y: position.y,
        width: size.width as i32,
        height: size.height as i32,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The work area of a 1920 x 1080 screen with a 48 px taskbar.
    const FULL_HD: Area = Area {
        x: 0,
        y: 0,
        width: 1920,
        height: 1032,
    };

    /// The work area of the screen in #307: 1340 x 720 with a 48 px taskbar.
    const SMALL: Area = Area {
        x: 0,
        y: 0,
        width: 1340,
        height: 672,
    };

    /// The outer size of the 1440 x 900 window at 100 % scaling: the title
    /// bar and the resize borders add 16 x 39.
    fn default_window_at(x: i32, y: i32) -> Area {
        Area {
            x,
            y,
            width: 1456,
            height: 939,
        }
    }

    #[test]
    fn a_window_inside_the_work_area_stays() {
        assert_eq!(place(default_window_at(200, 40), FULL_HD), Placement::Keep);
    }

    /// ★ Regression (#307): the window that the 1340 x 720 screen got.
    #[test]
    fn a_window_taller_than_the_work_area_is_maximized() {
        assert_eq!(place(default_window_at(0, 0), SMALL), Placement::Maximize);
        // Windows cut the width to the screen. The height is still too much.
        let cut = Area {
            x: -8,
            y: 0,
            width: 1356,
            height: 815,
        };
        assert_eq!(place(cut, SMALL), Placement::Maximize);
    }

    #[test]
    fn a_window_wider_than_the_work_area_is_maximized() {
        let wide = Area {
            x: 0,
            y: 0,
            width: 2000,
            height: 600,
        };
        assert_eq!(place(wide, FULL_HD), Placement::Maximize);
    }

    /// 1080p at 150 % scaling: the default window is 2160 x 1350 in physical
    /// pixels plus its frame.
    #[test]
    fn the_default_window_at_150_percent_on_1080p_is_maximized() {
        let scaled = Area {
            x: 100,
            y: 100,
            width: 2184,
            height: 1408,
        };
        assert_eq!(place(scaled, FULL_HD), Placement::Maximize);
    }

    #[test]
    fn a_window_that_fits_and_hangs_over_the_bottom_moves_up() {
        assert_eq!(
            place(default_window_at(200, 300), FULL_HD),
            Placement::MoveTo { x: 200, y: 93 }
        );
    }

    #[test]
    fn a_window_that_fits_and_hangs_over_the_right_moves_left() {
        assert_eq!(
            place(default_window_at(900, 40), FULL_HD),
            Placement::MoveTo { x: 464, y: 40 }
        );
    }

    /// A second screen left of the main one has negative coordinates.
    #[test]
    fn the_work_area_can_start_at_a_negative_origin() {
        let left_screen = Area {
            x: -1920,
            y: 0,
            width: 1920,
            height: 1032,
        };
        assert_eq!(
            place(default_window_at(-1800, 40), left_screen),
            Placement::Keep
        );
        assert_eq!(
            place(default_window_at(-2000, 40), left_screen),
            Placement::MoveTo { x: -1920, y: 40 }
        );
    }

    #[test]
    fn a_window_of_exactly_the_work_area_stays() {
        let exact = Area {
            x: 0,
            y: 0,
            width: 1340,
            height: 672,
        };
        assert_eq!(place(exact, SMALL), Placement::Keep);
    }
}
