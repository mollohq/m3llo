//! Facecam: the user's camera in their stream (12-STREAMING.md, "Facecam").
//!
//! The UI owns the wish (the Facecam switch, the place, the device, an open
//! preview). This module turns the wish into two things:
//!
//! - whether the camera device is open. It is open only while its picture
//!   goes somewhere: into the hosted stream, or into a preview on screen.
//! - whether the stream host draws the camera into the stream picture.
//!
//! The device opens and closes on a worker thread: an open can take seconds,
//! and the command loop must not wait for a camera driver. The same thread
//! reads the preview picture while a preview is open.
//!
//! Facecam is off at each app start. Nothing here saves the switch.
//!
//! macOS asks the user once whether m3llo may use the camera. The worker
//! never makes that question show: a camera that is not allowed does not
//! open, and the UI gets `Event::CameraPermissionChanged`. Only
//! `Command::RequestCameraPermission` asks (the ALLOW button of the Camera
//! row), so the question never comes at app start or when a stream starts.

use std::sync::mpsc;
use std::sync::OnceLock;
use std::sync::{Arc, Mutex};
use std::thread::JoinHandle;
use std::time::Duration;

use serde::{Deserialize, Serialize};
use tokio::sync::watch;

use crate::events::Event;

/// Where the camera sits in the game picture: one of six spots, one of
/// three sizes. The numbers are `MelloCameraSpot` and `MelloCameraSize`.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CameraPlace {
    /// 0 top right, 1 top left, 2 middle left, 3 middle right, 4 bottom
    /// left, 5 bottom right.
    pub spot: u32,
    /// 0 small, 1 medium, 2 large.
    pub size: u32,
}

impl Default for CameraPlace {
    /// Top right, medium: where every game starts.
    fn default() -> Self {
        Self { spot: 0, size: 1 }
    }
}

impl CameraPlace {
    pub const SPOTS: u32 = 6;
    pub const SIZES: u32 = 3;

    /// A place from numbers of any origin (a settings file, the UI): a
    /// value out of range becomes the default one.
    pub fn sanitized(spot: u32, size: u32) -> Self {
        let default = Self::default();
        Self {
            spot: if spot < Self::SPOTS {
                spot
            } else {
                default.spot
            },
            size: if size < Self::SIZES {
                size
            } else {
                default.size
            },
        }
    }
}

/// The camera device, for the UI.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CameraStatus {
    #[default]
    Closed,
    /// The device is being opened.
    Opening,
    Open,
    /// It did not open, or it stopped by itself (unplugged, taken by
    /// another app). A stream goes on without it.
    Failed,
}

/// A camera of this computer.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct CameraDevice {
    pub id: String,
    pub name: String,
}

/// What the stream host draws: read by the stream manager, which owns the
/// native host.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub(crate) struct CameraInStream {
    pub enabled: bool,
    pub place: CameraPlace,
}

fn stream_camera() -> &'static watch::Sender<CameraInStream> {
    static CHANNEL: OnceLock<watch::Sender<CameraInStream>> = OnceLock::new();
    CHANNEL.get_or_init(|| watch::channel(CameraInStream::default()).0)
}

/// For a stream manager: the camera wish, now and at each change.
pub(crate) fn subscribe_stream_camera() -> watch::Receiver<CameraInStream> {
    stream_camera().subscribe()
}

/// The side of the preview picture in pixels.
pub const PREVIEW_SIDE: u32 = 192;

/// The newest preview picture: (side, side, RGBA with straight alpha). The
/// UI takes it on a timer while a preview is on screen.
pub fn preview_slot() -> &'static crate::FrameSlot {
    static SLOT: OnceLock<crate::FrameSlot> = OnceLock::new();
    SLOT.get_or_init(Default::default)
}

/// The wish and the stream, as the rules need them.
#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub(crate) struct Wish {
    /// The Facecam switch.
    pub on: bool,
    /// A preview is on screen (the camera panel, the Settings section).
    pub preview: bool,
    /// This client hosts a stream.
    pub hosting: bool,
}

impl Wish {
    /// The device is open only while its picture goes somewhere.
    pub(crate) fn camera_open(self) -> bool {
        self.preview || (self.on && self.hosting)
    }

    /// The stream shows the camera. A paused stream shows none: the stream
    /// manager takes it out for the pause.
    pub(crate) fn in_stream(self) -> bool {
        self.on && self.hosting
    }
}

enum Op {
    /// The device to have open (`None`: closed) and whether a preview reads it.
    Want {
        device: Option<String>,
        preview: bool,
    },
    List,
    /// Head following on or off.
    Follow(bool),
    /// The user allowed the camera: a camera that is wanted opens now.
    Allowed,
}

/// The sender of a worker. The answer to the camera question comes on a
/// thread of the OS, at any time: it holds this, and finds `None` when the
/// worker is gone.
type OpSender = Arc<Mutex<Option<mpsc::Sender<Op>>>>;

/// True when the OS lets m3llo open a camera. Always true on Windows and
/// Linux, and with the test camera.
fn camera_allowed() -> bool {
    let status = unsafe { mello_sys::mello_camera_permission_status() };
    status == mello_sys::MelloCameraPermission_MELLO_CAMERA_PERMISSION_GRANTED
}

/// The context pointer for the worker thread. The camera calls of libmello
/// lock inside the camera feed, and the worker stops before the context
/// goes (the client field order, see `Client::facecam`).
struct SendCtx(*mut mello_sys::MelloContext);
unsafe impl Send for SendCtx {}

pub(crate) struct CameraWorker {
    tx: OpSender,
    thread: Option<JoinHandle<()>>,
}

impl CameraWorker {
    fn start(ctx: *mut mello_sys::MelloContext, events: mpsc::Sender<Event>) -> Self {
        let (tx, rx) = mpsc::channel();
        let ctx = SendCtx(ctx);
        let thread = std::thread::Builder::new()
            .name("facecam".into())
            .spawn(move || run(ctx, rx, events))
            .map_err(|e| log::error!("[facecam] worker thread did not start: {e}"))
            .ok();
        Self {
            tx: Arc::new(Mutex::new(Some(tx))),
            thread,
        }
    }

    fn send(&self, op: Op) {
        send_op(&self.tx, op);
    }
}

fn send_op(tx: &OpSender, op: Op) {
    if let Ok(guard) = tx.lock() {
        if let Some(tx) = guard.as_ref() {
            let _ = tx.send(op);
        }
    }
}

impl Drop for CameraWorker {
    fn drop(&mut self) {
        // The worker closes the camera and ends when the channel closes.
        if let Ok(mut guard) = self.tx.lock() {
            guard.take();
        }
        if let Some(thread) = self.thread.take() {
            let _ = thread.join();
        }
    }
}

fn list_cameras(ctx: *mut mello_sys::MelloContext) -> Vec<CameraDevice> {
    const MAX: usize = 16;
    let mut raw = vec![
        mello_sys::MelloDevice {
            id: std::ptr::null(),
            name: std::ptr::null(),
            is_default: false,
        };
        MAX
    ];
    let count = unsafe { mello_sys::mello_camera_list(ctx, raw.as_mut_ptr(), MAX as i32) };
    let count = count.clamp(0, MAX as i32) as usize;
    let text = |p: *const std::os::raw::c_char| {
        if p.is_null() {
            String::new()
        } else {
            unsafe { std::ffi::CStr::from_ptr(p) }
                .to_string_lossy()
                .into_owned()
        }
    };
    let cameras = raw[..count]
        .iter()
        .map(|d| CameraDevice {
            id: text(d.id),
            name: text(d.name),
        })
        .collect();
    unsafe { mello_sys::mello_free_device_list(raw.as_mut_ptr(), count as i32) };
    cameras
}

fn status_of(state: mello_sys::MelloCameraState) -> CameraStatus {
    match state {
        mello_sys::MelloCameraState_MELLO_CAMERA_OPEN => CameraStatus::Open,
        mello_sys::MelloCameraState_MELLO_CAMERA_FAILED => CameraStatus::Failed,
        _ => CameraStatus::Closed,
    }
}

/// The worker: the latest wish wins, then the device follows it.
fn run(ctx: SendCtx, rx: mpsc::Receiver<Op>, events: mpsc::Sender<Event>) {
    let ctx = ctx.0;
    let mut want: Option<String> = None;
    let mut have: Option<String> = None;
    let mut preview = false;
    // The wanted camera did not open because the OS does not allow it.
    let mut blocked = false;
    let mut reported = CameraStatus::Closed;
    let mut serial: u64 = 0;
    let mut rgba = vec![0u8; (PREVIEW_SIDE * PREVIEW_SIDE * 4) as usize];
    let report = |status: CameraStatus, reported: &mut CameraStatus| {
        if *reported != status {
            *reported = status;
            log::info!("[facecam] camera {status:?}");
            let _ = events.send(Event::CameraStatusChanged { status });
        }
    };

    loop {
        // While the device is open the worker looks at it: 30 times per
        // second for a preview picture, 4 times for a camera that stopped
        // by itself.
        let first = if have.is_some() {
            let wait = if preview && !blocked { 33 } else { 250 };
            match rx.recv_timeout(Duration::from_millis(wait)) {
                Ok(op) => Some(op),
                Err(mpsc::RecvTimeoutError::Timeout) => None,
                Err(mpsc::RecvTimeoutError::Disconnected) => break,
            }
        } else {
            match rx.recv() {
                Ok(op) => Some(op),
                Err(_) => break,
            }
        };
        // Every wish that waits: only the last one counts.
        let mut list = false;
        let mut follow: Option<bool> = None;
        for op in first.into_iter().chain(rx.try_iter()) {
            match op {
                Op::Want { device, preview: p } => {
                    want = device;
                    preview = p;
                }
                Op::List => list = true,
                Op::Follow(f) => follow = Some(f),
                Op::Allowed => {
                    // The camera that was wanted and not allowed: try again.
                    if blocked {
                        have = None;
                    }
                }
            }
        }
        // The user turned m3llo on in System Settings: the camera that
        // waits for it opens with no other step.
        if blocked && camera_allowed() {
            have = None;
            let _ = events.send(Event::CameraPermissionChanged { allowed: true });
        }
        // Before an open: a camera that opens starts with the right mode.
        if let Some(follow) = follow {
            log::info!(
                "[facecam] head following {}",
                if follow { "on" } else { "off" }
            );
            unsafe { mello_sys::mello_camera_set_follow_head(ctx, follow) };
        }
        if list {
            let cameras = list_cameras(ctx);
            log::info!("[facecam] {} camera(s) found", cameras.len());
            let _ = events.send(Event::CamerasListed { cameras });
            // With the list: the Camera row shows before a camera is tried.
            let _ = events.send(Event::CameraPermissionChanged {
                allowed: camera_allowed(),
            });
        }

        if want != have {
            if have.is_some() {
                if !blocked {
                    unsafe { mello_sys::mello_camera_close(ctx) };
                }
                have = None;
                serial = 0;
            }
            blocked = false;
            if let Some(device) = want.clone() {
                if !camera_allowed() {
                    // Never open here: an open would make macOS ask, and
                    // this can be the start of a stream.
                    log::info!("[facecam] the camera is not allowed for m3llo; it stays closed");
                    blocked = true;
                    have = Some(device);
                    let _ = events.send(Event::CameraPermissionChanged { allowed: false });
                    report(CameraStatus::Failed, &mut reported);
                    continue;
                }
                report(CameraStatus::Opening, &mut reported);
                let id = std::ffi::CString::new(device.as_str()).unwrap_or_default();
                let id_ptr = if device.is_empty() {
                    std::ptr::null()
                } else {
                    id.as_ptr()
                };
                let result = unsafe { mello_sys::mello_camera_open(ctx, id_ptr) };
                if result != mello_sys::MelloResult_MELLO_OK {
                    log::warn!("[facecam] the camera did not open");
                }
                // Open or failed, this is the device the wish names: a new
                // try needs a new wish (the switch off and on, or a
                // preview closed and opened).
                have = Some(device);
            }
        }

        let status = if blocked {
            CameraStatus::Failed
        } else if have.is_some() {
            status_of(unsafe { mello_sys::mello_camera_state(ctx) })
        } else {
            CameraStatus::Closed
        };
        report(status, &mut reported);

        if have.is_some() && preview && !blocked {
            let written = unsafe {
                mello_sys::mello_camera_preview(
                    ctx,
                    PREVIEW_SIDE,
                    true,
                    rgba.as_mut_ptr(),
                    &mut serial,
                )
            };
            if written == 1 {
                if let Ok(mut slot) = preview_slot().lock() {
                    *slot = Some((PREVIEW_SIDE, PREVIEW_SIDE, rgba.clone()));
                }
            }
        } else if !preview {
            if let Ok(mut slot) = preview_slot().lock() {
                *slot = None;
            }
        }
    }

    if have.is_some() && !blocked {
        unsafe { mello_sys::mello_camera_close(ctx) };
    }
}

/// `Command::RequestCameraPermission`. Not asked yet: the question of
/// macOS, and its answer to the UI and to the worker. Said no before:
/// macOS does not ask twice, so the Camera list of System Settings opens.
fn request_camera_permission(worker: OpSender, events: mpsc::Sender<Event>) {
    let status = unsafe { mello_sys::mello_camera_permission_status() };
    if status == mello_sys::MelloCameraPermission_MELLO_CAMERA_PERMISSION_DENIED {
        log::info!("[facecam] the camera was refused before: opening System Settings");
        #[cfg(target_os = "macos")]
        {
            let pane = "x-apple.systempreferences:com.apple.preference.security?Privacy_Camera";
            if let Err(e) = std::process::Command::new("/usr/bin/open")
                .arg(pane)
                .spawn()
            {
                log::warn!("[facecam] cannot open the Camera settings: {e}");
            }
        }
        let _ = events.send(Event::CameraPermissionChanged { allowed: false });
        return;
    }

    struct Answer {
        worker: OpSender,
        events: mpsc::Sender<Event>,
    }
    unsafe extern "C" fn on_answer(user_data: *mut std::ffi::c_void, granted: bool) {
        let answer = Box::from_raw(user_data as *mut Answer);
        log::info!(
            "[facecam] camera permission: {}",
            if granted { "allowed" } else { "not allowed" }
        );
        let _ = answer
            .events
            .send(Event::CameraPermissionChanged { allowed: granted });
        if granted {
            send_op(&answer.worker, Op::Allowed);
        }
    }
    log::info!("[facecam] asking for the camera");
    let answer = Box::new(Answer { worker, events });
    unsafe {
        mello_sys::mello_camera_request_permission(
            Some(on_answer),
            Box::into_raw(answer) as *mut std::ffi::c_void,
        );
    }
}

/// The Facecam state of a client.
pub(crate) struct Facecam {
    on: bool,
    preview: bool,
    /// The device the user chose; empty: the first camera.
    device: String,
    place: CameraPlace,
    worker: Option<CameraWorker>,
    /// What the worker was told last.
    sent: Option<(Option<String>, bool)>,
}

impl Facecam {
    pub(crate) fn new() -> Self {
        Self {
            on: false,
            preview: false,
            device: String::new(),
            place: CameraPlace::default(),
            worker: None,
            sent: None,
        }
    }
}

impl super::Client {
    fn facecam_worker(&mut self) -> &CameraWorker {
        let ctx = self.voice.mello_ctx();
        let events = self.event_tx.clone();
        self.facecam
            .worker
            .get_or_insert_with(|| CameraWorker::start(ctx, events))
    }

    /// Makes the camera and the stream follow the wish. Called after each
    /// Facecam command and where a hosted stream starts and ends.
    pub(super) fn sync_facecam(&mut self) {
        let wish = Wish {
            on: self.facecam.on,
            preview: self.facecam.preview,
            hosting: self.stream_session.is_some(),
        };
        let in_stream = CameraInStream {
            enabled: wish.in_stream(),
            place: self.facecam.place,
        };
        stream_camera().send_if_modified(|current| {
            let changed = *current != in_stream;
            *current = in_stream;
            changed
        });

        let device = wish.camera_open().then(|| self.facecam.device.clone());
        let next = (device, self.facecam.preview);
        if self.facecam.sent.as_ref() == Some(&next) {
            return;
        }
        // No worker for a camera that was never wanted.
        if self.facecam.worker.is_none() && next.0.is_none() {
            return;
        }
        log::info!(
            "[facecam] on={} preview={} hosting={}: camera {}, in the stream {}",
            wish.on,
            wish.preview,
            wish.hosting,
            if next.0.is_some() { "open" } else { "closed" },
            in_stream.enabled
        );
        self.facecam_worker().send(Op::Want {
            device: next.0.clone(),
            preview: next.1,
        });
        self.facecam.sent = Some(next);
    }

    pub(super) fn handle_set_facecam(&mut self, on: bool) {
        if self.facecam.on == on {
            return;
        }
        self.facecam.on = on;
        self.sync_facecam();
    }

    pub(super) fn handle_set_facecam_place(&mut self, spot: u32, size: u32) {
        self.facecam.place = CameraPlace::sanitized(spot, size);
        self.sync_facecam();
    }

    pub(super) fn handle_set_camera_device(&mut self, id: String) {
        if self.facecam.device == id {
            return;
        }
        self.facecam.device = id;
        self.sync_facecam();
    }

    pub(super) fn handle_set_camera_preview(&mut self, open: bool) {
        if self.facecam.preview == open {
            return;
        }
        self.facecam.preview = open;
        self.sync_facecam();
    }

    pub(super) fn handle_set_camera_follow_head(&mut self, follow: bool) {
        self.facecam_worker().send(Op::Follow(follow));
    }

    pub(super) fn handle_list_cameras(&mut self) {
        self.facecam_worker().send(Op::List);
    }

    pub(super) fn handle_request_camera_permission(&mut self) {
        let events = self.event_tx.clone();
        let worker = self.facecam_worker().tx.clone();
        request_camera_permission(worker, events);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_camera_is_closed_while_its_picture_goes_nowhere() {
        // Off: closed in every state.
        for hosting in [false, true] {
            let wish = Wish {
                on: false,
                preview: false,
                hosting,
            };
            assert!(!wish.camera_open());
            assert!(!wish.in_stream());
        }
        // On with no stream and no preview: still closed.
        let idle = Wish {
            on: true,
            preview: false,
            hosting: false,
        };
        assert!(!idle.camera_open());
        assert!(!idle.in_stream());
    }

    #[test]
    fn a_stream_with_facecam_on_opens_the_camera_and_shows_it() {
        let live = Wish {
            on: true,
            preview: false,
            hosting: true,
        };
        assert!(live.camera_open());
        assert!(live.in_stream());
    }

    #[test]
    fn a_preview_opens_the_camera_and_puts_nothing_in_the_stream() {
        // The panel is open, the switch is off, a stream runs: the person
        // sees the picture first, the crew does not.
        let looking = Wish {
            on: false,
            preview: true,
            hosting: true,
        };
        assert!(looking.camera_open());
        assert!(!looking.in_stream());
    }

    #[test]
    fn a_place_out_of_range_becomes_the_start_place() {
        assert_eq!(CameraPlace::default(), CameraPlace { spot: 0, size: 1 });
        assert_eq!(
            CameraPlace::sanitized(5, 2),
            CameraPlace { spot: 5, size: 2 }
        );
        assert_eq!(
            CameraPlace::sanitized(6, 0),
            CameraPlace { spot: 0, size: 0 }
        );
        assert_eq!(
            CameraPlace::sanitized(2, 9),
            CameraPlace { spot: 2, size: 1 }
        );
    }
}
