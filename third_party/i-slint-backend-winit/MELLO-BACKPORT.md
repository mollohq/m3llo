# i-slint-backend-winit 1.18.1 with slint#13568

This is a temporary copy. Remove it when a Slint release has the fix
(expected 1.18.2). Tracking issue: https://github.com/mollohq/mello/issues/159

## Why

On Windows, Slint 1.18.1 repaints only the changed parts of the window after a
minimize and restore. The rest of the window shows as transparent.

- Bug report: https://github.com/slint-ui/slint/issues/13537
- Fix: https://github.com/slint-ui/slint/pull/13568 (Slint master `08a297b`)

## What is here

- The `i-slint-backend-winit` 1.18.1 crate from crates.io (upstream commit
  `372cf0e`, see `.cargo_vcs_info.json`), without `Cargo.lock` and
  `Cargo.toml.orig`.
- `08a297b` applied to `winitwindowadapter.rs`
  (`mark_windows_update_region_dirty`, 33 lines).
- The cursor override, a change of our own (see below). Each changed place
  has a `mello:` comment.

The root `Cargo.toml` puts this copy in place with `[patch.crates-io]` and
excludes it from the workspace.

## The cursor override (a first try, not upstream)

The Cursor choice in Settings replaces the default arrow of the main window
with a picture (`client/src/cursor.rs`). Slint sets the cursor for each
`TouchArea`, and a `TouchArea` with no `mouse-cursor` asks for the built-in
default. About half of the 271 `TouchArea`s of the client do that, modal
backdrops included. So the client cannot replace the arrow from `.slint`.

- `set_default_cursor_override` in `lib.rs`: the client gives a window the
  cursor that it shows when Slint asks for the built-in default. All other
  cursors stay.
- `winitwindowadapter.rs`, `set_mouse_cursor`: applies the override. A
  built-in cursor drops a custom cursor that still waits for the event loop.
- `winitwindowadapter.rs`, the custom cursor image: 1x on macOS. winit makes
  the macOS cursor as large in points as the image is in pixels, so an image
  at the display scale shows at twice its size on a Retina display.

When this copy goes away, the cursor choice needs the same hook in Slint, or
it goes away too.
