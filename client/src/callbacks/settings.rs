use mello_core::Command;
use slint::ComponentHandle;

use crate::app_context::AppContext;
use crate::avatar;
use crate::platform;
use crate::{MainWindow, Settings};
use tokio::sync::mpsc::UnboundedSender;

/// Stop an active diagnostic capture: restore log verbosity, slice the captured
/// window out of the log file, and kick off the upload. Shared by the manual
/// Stop button and the safety auto-stop timer.
/// The clip key of these settings, for the hotkey manager.
pub(crate) fn clip_binding(settings: &Settings) -> Option<platform::hotkeys::PttBinding> {
    settings
        .clip_key
        .as_deref()
        .and_then(platform::hotkeys::parse_ptt_string)
        .map(|(binding, _)| binding)
}

/// The clip key as the clip button and Keybinds show it, or "" with no key.
pub(crate) fn clip_key_label(settings: &Settings) -> String {
    settings
        .clip_key
        .as_deref()
        .and_then(platform::hotkeys::parse_ptt_string)
        .map(|(_, label)| label)
        .unwrap_or_default()
}

/// The stream key of these settings, for the hotkey manager.
pub(crate) fn stream_binding(settings: &Settings) -> Option<platform::hotkeys::PttBinding> {
    settings
        .stream_key
        .as_deref()
        .and_then(platform::hotkeys::parse_ptt_string)
        .map(|(binding, _)| binding)
}

/// The stream key as the Keybinds row shows it, or "" with no key.
pub(crate) fn stream_key_label(settings: &Settings) -> String {
    settings
        .stream_key
        .as_deref()
        .and_then(platform::hotkeys::parse_ptt_string)
        .map(|(_, label)| label)
        .unwrap_or_default()
}

/// Shows the stream key row of Keybinds as these settings have it.
fn show_stream_key_settings(app: &MainWindow, settings: &Settings) {
    app.set_stream_key_label(stream_key_label(settings).into());
    app.set_settings_stream_key_warning("".into());
    app.set_settings_stream_binding(false);
}

/// A binding of Keybinds that holds a key.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum KeyOwner {
    PushToTalk,
    Clip,
    StreamKey,
}

impl KeyOwner {
    /// The Keybinds warning: this binding uses `key` already.
    fn warning(self, tr: &crate::Tr<'_>, key: &str) -> slint::SharedString {
        match self {
            Self::PushToTalk => tr.invoke_key_taken_by_ptt(key.into()),
            Self::Clip => tr.invoke_key_taken_by_clip(key.into()),
            Self::StreamKey => tr.invoke_key_taken_by_stream_key(key.into()),
        }
    }
}

/// The binding other than the stream key that uses this key.
fn stream_key_taken_by(settings: &Settings, raw: &str) -> Option<KeyOwner> {
    if settings.ptt_key.as_deref() == Some(raw) {
        Some(KeyOwner::PushToTalk)
    } else if settings.clip_key.as_deref() == Some(raw) {
        Some(KeyOwner::Clip)
    } else {
        None
    }
}

/// The binding other than the clip key that uses this key.
fn clip_key_taken_by(settings: &Settings, raw: &str) -> Option<KeyOwner> {
    if settings.ptt_key.as_deref() == Some(raw) {
        Some(KeyOwner::PushToTalk)
    } else if settings.stream_key.as_deref() == Some(raw) {
        Some(KeyOwner::StreamKey)
    } else {
        None
    }
}

/// The clip qualities of the Game clips section, in the dropdown's rows.
fn game_clip_qualities(tr: &crate::Tr<'_>) -> Vec<crate::AudioDeviceData> {
    use mello_core::events::GameClipQuality;
    [
        GameClipQuality::P1080Fps60,
        GameClipQuality::P720Fps60,
        GameClipQuality::P720Fps30,
    ]
    .into_iter()
    .map(|q| crate::AudioDeviceData {
        id: q.as_str().into(),
        name: game_clip_quality_name(tr, q),
        is_default: q == GameClipQuality::default(),
    })
    .collect()
}

fn game_clip_quality_name(
    tr: &crate::Tr<'_>,
    quality: mello_core::events::GameClipQuality,
) -> slint::SharedString {
    use mello_core::events::GameClipQuality;
    let (height, fps) = match quality {
        GameClipQuality::P1080Fps60 => (1080, 60),
        GameClipQuality::P720Fps60 => (720, 60),
        GameClipQuality::P720Fps30 => (720, 30),
    };
    tr.invoke_game_clip_quality(height, fps)
}

/// Shows the Game clips section as these settings have it.
fn show_game_clip_settings(app: &MainWindow, settings: &Settings) {
    let quality =
        mello_core::events::GameClipQuality::parse(&settings.game_clip_quality).unwrap_or_default();
    app.set_settings_game_clips_enabled(settings.game_clips_enabled);
    app.set_settings_game_clip_quality(quality.as_str().into());
    app.set_settings_game_clip_quality_name(game_clip_quality_name(
        &app.global::<crate::Tr>(),
        quality,
    ));
}

/// The rows of the Language dropdown: "System" (id "", from `Tr`), then
/// English and each bundled language by its own name.
fn language_choices(tr: &crate::Tr<'_>, bundled: &[&str]) -> Vec<crate::AudioDeviceData> {
    let system = crate::AudioDeviceData {
        id: "".into(),
        name: tr.get_language_system(),
        is_default: false,
    };
    std::iter::once(system)
        .chain(
            crate::locale::setting_choices(bundled)
                .into_iter()
                .map(|tag| crate::AudioDeviceData {
                    name: crate::locale::native_name(&tag).into(),
                    id: tag.into(),
                    is_default: false,
                }),
        )
        .collect()
}

/// Shows the Language row as these settings have it. `started_with` is the
/// setting of this run: another value needs a restart, and the restart
/// panel shows under the row.
fn show_language_settings(app: &MainWindow, settings: &Settings, started_with: &str) {
    let tag = settings.language.as_str();
    let name = if tag.is_empty() {
        app.global::<crate::Tr>().get_language_system()
    } else {
        crate::locale::native_name(tag).into()
    };
    app.set_settings_language(tag.into());
    app.set_settings_language_restart_name(crate::locale::unbreakable_name(&name).into());
    app.set_settings_language_name(name);
    app.set_settings_language_restart(tag != started_with);
    app.set_settings_language_keep_name(
        crate::locale::native_name(&crate::locale::ui_language()).into(),
    );
}

/// Saves the Language setting and sends the account the language of the
/// next start (specs/features/LOCALIZATION.md section 9a).
fn save_language(
    settings: &mut Settings,
    tag: &str,
    cmd: &UnboundedSender<Command>,
    app: Option<&MainWindow>,
    started_with: &str,
) {
    settings.language = tag.trim().to_string();
    settings.save();
    log::info!(
        "[settings] language = {:?} (applies at the next start)",
        settings.language
    );
    let _ = cmd.send(Command::SetAccountLanguage {
        lang_tag: crate::locale::language_for_setting(&settings.language),
    });
    if let Some(app) = app {
        show_language_settings(app, settings, started_with);
    }
}

fn stop_diagnostic_capture(app: &MainWindow, cmd: &UnboundedSender<Command>) {
    if !crate::diag_capture::is_active() {
        return;
    }
    app.set_diag_capturing(false);
    let _ = cmd.send(Command::SetDiagnosticCapture { enabled: false });

    match crate::diag_capture::finish() {
        Some((path, capture_id)) => {
            app.set_diag_status("Uploading…".into());
            let _ = cmd.send(Command::UploadDiagnosticLog {
                local_path: path.to_string_lossy().to_string(),
                capture_id,
            });
        }
        None => {
            app.set_diag_status("Capture stopped (nothing to upload).".into());
        }
    }
}

pub fn wire(ctx: &AppContext) {
    // The clip button names the clip key from the first frame.
    ctx.app
        .set_clip_key_label(clip_key_label(&ctx.settings.borrow()).into());
    // Game clips: Windows and macOS (CLIPS.md 15.12 and 15.12a).
    ctx.app
        .set_game_clips_available(cfg!(any(windows, target_os = "macos")));
    {
        // macOS: the Screen Recording permission, asked from Settings only.
        let cmd = ctx.cmd_tx.clone();
        ctx.app.on_game_clips_permission_requested(move || {
            log::info!("UI: allow screen recording for game clips");
            let _ = cmd.send(Command::RequestGameClipPermission);
        });
    }
    ctx.app
        .set_settings_game_clip_qualities(slint::ModelRc::new(slint::VecModel::from(
            game_clip_qualities(&ctx.app.global::<crate::Tr>()),
        )));
    show_game_clip_settings(&ctx.app, &ctx.settings.borrow());
    show_stream_key_settings(&ctx.app, &ctx.settings.borrow());
    // The language setting of this run. `locale::startup` chose the UI
    // language from it; a change applies at the next start.
    let started_with_language: std::rc::Rc<str> = ctx.settings.borrow().language.as_str().into();
    ctx.app
        .set_settings_languages(slint::ModelRc::new(slint::VecModel::from(
            language_choices(&ctx.app.global::<crate::Tr>(), &crate::locale::bundled()),
        )));
    show_language_settings(&ctx.app, &ctx.settings.borrow(), &started_with_language);

    // --- About: the Third-party notices view fills its model on the first open ---
    {
        let app_weak = ctx.app.as_weak();
        ctx.app.on_about_notices_requested(move || {
            let Some(app) = app_weak.upgrade() else {
                return;
            };
            if slint::Model::row_count(&app.get_settings_notices()) == 0 {
                let rows = crate::about::entries();
                log::info!("[about] notices view opened, {} records", rows.len());
                app.set_settings_notices(slint::ModelRc::new(slint::VecModel::from(rows)));
            }
        });
    }

    // --- About: opening the tab shows the testers and asks for their avatars ---
    {
        let app_weak = ctx.app.as_weak();
        let cmd = ctx.cmd_tx.clone();
        let store = ctx.testers.clone();
        ctx.app.on_about_opened(move || {
            let Some(app) = app_weak.upgrade() else {
                return;
            };
            crate::about::on_opened(&app, &store, &cmd);
        });
    }

    // --- Settings modal open ---
    {
        let cmd = ctx.cmd_tx.clone();
        let app_weak = ctx.app.as_weak();
        let s = ctx.settings.clone();
        let prof_st = ctx.profile_avatar_state.clone();
        let started_with_language = started_with_language.clone();
        ctx.app.on_settings_requested(move || {
            let _ = cmd.send(Command::ListAudioDevices);
            // Games tab data: adapter list + install detection + Riot status.
            let _ = cmd.send(Command::LoadGamesSettings);
            if let Some(app) = app_weak.upgrade() {
                let settings = s.borrow();
                app.set_settings_start_on_boot(settings.start_on_boot);
                app.set_settings_start_minimized(settings.start_minimized);
                app.set_settings_close_to_tray(settings.close_to_tray);
                app.set_settings_auto_connect(settings.auto_connect);
                app.set_settings_minimize_on_join(settings.minimize_on_join);
                app.set_settings_hw_acceleration(settings.hardware_acceleration);
                app.set_settings_cursor(settings.cursor.as_str().into());
                app.set_settings_show_openh264(cfg!(target_os = "linux"));
                app.set_settings_openh264_enabled(settings.openh264_enabled);
                app.set_settings_input_volume(settings.input_volume);
                app.set_settings_output_volume(settings.output_volume);
                app.set_settings_sounds(settings.sound_settings());
                app.set_settings_noise_suppression(settings.noise_suppression);
                app.set_settings_echo_cancellation(settings.echo_cancellation);
                app.set_settings_echo_suppression(settings.echo_suppression);
                app.set_settings_agc(settings.agc);
                app.set_settings_ptt_mode(settings.input_mode == "push_to_talk");
                app.set_settings_vad_threshold(settings.vad_threshold);
                app.set_settings_vad_auto(settings.vad_auto);
                app.set_settings_hud_enabled(settings.hud_enabled);
                app.set_settings_hud_overlay_opacity(settings.hud_overlay_opacity);
                app.set_settings_hud_clip_toasts(settings.hud_show_clip_toasts);
                app.set_settings_share_game_activity(settings.share_game_activity);
                // "" is no key: Settings shows its own prompt for it.
                let ptt_label = settings
                    .ptt_key
                    .as_deref()
                    .and_then(platform::hotkeys::parse_ptt_string)
                    .map(|(_, label)| label)
                    .unwrap_or_default();
                app.set_settings_ptt_key_label(ptt_label.into());
                app.set_clip_key_label(clip_key_label(&settings).into());
                app.set_settings_clip_key_warning("".into());
                app.set_settings_clip_binding(false);
                show_game_clip_settings(&app, &settings);
                show_stream_key_settings(&app, &settings);
                show_language_settings(&app, &settings, &started_with_language);
                *prof_st.lock().unwrap() = avatar::AvatarGridState::new();
                app.set_profile_selected_avatar(-1);
                app.set_profile_grid_expanded(false);
                app.set_profile_nickname_value(app.get_user_name());
                app.set_settings_open(true);
            }
        });
    }

    // --- Device selection ---
    {
        let cmd = ctx.cmd_tx.clone();
        let s = ctx.settings.clone();
        ctx.app.on_capture_device_selected(move |id| {
            let id_str = id.to_string();
            let _ = cmd.send(Command::SetCaptureDevice { id: id_str.clone() });
            let mut settings = s.borrow_mut();
            settings.capture_device_id = Some(id_str);
            settings.save();
        });
    }
    {
        let cmd = ctx.cmd_tx.clone();
        let s = ctx.settings.clone();
        ctx.app.on_playback_device_selected(move |id| {
            let id_str = id.to_string();
            let _ = cmd.send(Command::SetPlaybackDevice { id: id_str.clone() });
            let mut settings = s.borrow_mut();
            settings.playback_device_id = Some(id_str);
            settings.save();
        });
    }
    {
        let cmd = ctx.cmd_tx.clone();
        let app_weak = ctx.app.as_weak();
        ctx.app.on_mic_test_toggled(move || {
            if let Some(app) = app_weak.upgrade() {
                let enabled = app.get_mic_testing();
                let _ = cmd.send(Command::SetLoopback { enabled });
            }
        });
    }

    // --- Diagnostic capture (debug panel) ---
    {
        let cmd = ctx.cmd_tx.clone();
        let app_weak = ctx.app.as_weak();
        let autostop = ctx.diag_autostop_timer.clone();
        ctx.app.on_diagnostic_capture_toggled(move || {
            let Some(app) = app_weak.upgrade() else {
                return;
            };
            // main.slint has already flipped diag-capturing for us.
            if app.get_diag_capturing() {
                match crate::diag_capture::begin() {
                    Some(_id) => {
                        let _ = cmd.send(Command::SetDiagnosticCapture { enabled: true });
                        app.set_diag_status(
                            "Recording… reproduce the issue, then press Stop.".into(),
                        );
                        // Safety auto-stop after 5 minutes.
                        let timer = slint::Timer::default();
                        let cmd2 = cmd.clone();
                        let app_weak2 = app.as_weak();
                        timer.start(
                            slint::TimerMode::SingleShot,
                            std::time::Duration::from_secs(5 * 60),
                            move || {
                                if let Some(app) = app_weak2.upgrade() {
                                    stop_diagnostic_capture(&app, &cmd2);
                                }
                            },
                        );
                        *autostop.borrow_mut() = Some(timer);
                    }
                    None => {
                        app.set_diag_capturing(false);
                        app.set_diag_status("Capture unavailable (no log file).".into());
                    }
                }
            } else {
                *autostop.borrow_mut() = None;
                stop_diagnostic_capture(&app, &cmd);
            }
        });
    }

    // --- Settings toggles ---
    {
        let s = ctx.settings.clone();
        ctx.app.on_setting_changed_start_on_boot(move |v| {
            let mut settings = s.borrow_mut();
            settings.start_on_boot = v;
            settings.save();
            if let Err(e) = crate::autolaunch::set_start_on_boot(v) {
                log::warn!("Failed to set start on boot: {}", e);
            }
        });
    }
    {
        let s = ctx.settings.clone();
        ctx.app.on_setting_changed_start_minimized(move |v| {
            let mut settings = s.borrow_mut();
            settings.start_minimized = v;
            settings.save();
        });
    }
    {
        let s = ctx.settings.clone();
        ctx.app.on_setting_changed_close_to_tray(move |v| {
            let mut settings = s.borrow_mut();
            settings.close_to_tray = v;
            settings.save();
        });
    }
    {
        let s = ctx.settings.clone();
        ctx.app.on_setting_changed_auto_connect(move |v| {
            let mut settings = s.borrow_mut();
            settings.auto_connect = v;
            settings.save();
        });
    }
    {
        let s = ctx.settings.clone();
        ctx.app.on_setting_changed_minimize_on_join(move |v| {
            let mut settings = s.borrow_mut();
            settings.minimize_on_join = v;
            settings.save();
        });
    }
    {
        let s = ctx.settings.clone();
        ctx.app.on_setting_changed_hw_acceleration(move |v| {
            let mut settings = s.borrow_mut();
            settings.hardware_acceleration = v;
            settings.save();
        });
    }
    // Settings, Profile: show or hide the user's own OG badge in every crew
    // (crew quests gift 5). The server keeps the choice with the badge.
    {
        let tx = ctx.cmd_tx.clone();
        ctx.app
            .global::<crate::OgBadge>()
            .on_show_changed(move |show| {
                let _ = tx.send(Command::SetOgBadgeHidden { hidden: !show });
            });
    }
    // Every UserAvatar asks if its user shows the OG badge. The set is filled
    // from crew state (handlers/presence.rs, apply_og), which bumps
    // `OgBadge.revision` when it changes.
    {
        let og_members = ctx.og_members.clone();
        ctx.app
            .global::<crate::OgBadge>()
            .on_shows(move |_revision, id| og_members.borrow().contains(id.as_str()));
    }
    // The cursor of the main window (cursor.rs). It applies at once.
    {
        let s = ctx.settings.clone();
        let app_weak = ctx.app.as_weak();
        ctx.app.on_setting_changed_cursor(move |id| {
            let mut settings = s.borrow_mut();
            settings.cursor = id.to_string();
            settings.save();
            if let Some(app) = app_weak.upgrade() {
                crate::cursor::apply(&app, id.as_str());
            }
        });
    }
    {
        let s = ctx.settings.clone();
        ctx.app.on_setting_changed_openh264_enabled(move |v| {
            let mut settings = s.borrow_mut();
            settings.openh264_enabled = v;
            settings.save();
        });
    }
    // --- The UI language (specs/features/LOCALIZATION.md section 9) ---
    {
        let s = ctx.settings.clone();
        let cmd = ctx.cmd_tx.clone();
        let app_weak = ctx.app.as_weak();
        let started_with_language = started_with_language.clone();
        ctx.app.on_setting_changed_language(move |tag| {
            save_language(
                &mut s.borrow_mut(),
                &tag,
                &cmd,
                app_weak.upgrade().as_ref(),
                &started_with_language,
            );
        });
    }
    // "Keep": the setting goes back to the value of this run. No restart.
    {
        let s = ctx.settings.clone();
        let cmd = ctx.cmd_tx.clone();
        let app_weak = ctx.app.as_weak();
        let started_with_language = started_with_language.clone();
        ctx.app.on_language_keep_clicked(move || {
            log::info!(
                "[settings] keep the language of this run ({:?})",
                &*started_with_language
            );
            save_language(
                &mut s.borrow_mut(),
                &started_with_language,
                &cmd,
                app_weak.upgrade().as_ref(),
                &started_with_language,
            );
        });
    }
    // "Restart now": ask for a restart, then quit the same way as the tray
    // "Quit". `lib.rs::run` starts the app again after the quit.
    {
        let restart = ctx.restart.clone();
        ctx.app.on_language_restart_clicked(move || {
            log::info!("[settings] restart now to apply the language");
            match restart.borrow().as_ref() {
                Some(request) => request(),
                None => log::warn!("[settings] no restart hook: the app only quits"),
            }
            crate::quit_voice::request_quit("restart to apply the language");
        });
    }
    // HUD settings
    {
        let s = ctx.settings.clone();
        let hud = ctx.hud_manager.clone();
        let fg = ctx.fg_monitor.clone();
        ctx.app.on_setting_changed_hud_enabled(move |v| {
            let mut settings = s.borrow_mut();
            settings.hud_enabled = v;
            settings.save();
            fg.borrow_mut().set_hud_enabled(v);
            if !v {
                hud.shutdown();
            }
            log::info!("[settings] hud_enabled = {}", v);
        });
    }
    {
        let s = ctx.settings.clone();
        let hud = ctx.hud_manager.clone();
        ctx.app.on_setting_changed_hud_overlay_opacity(move |v| {
            let mut settings = s.borrow_mut();
            settings.hud_overlay_opacity = v;
            settings.save();
            hud.push_settings(crate::hud_manager::HudSettings {
                overlay_opacity: v,
                show_clip_toasts: settings.hud_show_clip_toasts,
            });
        });
    }
    {
        let s = ctx.settings.clone();
        let hud = ctx.hud_manager.clone();
        ctx.app.on_setting_changed_hud_clip_toasts(move |v| {
            let mut settings = s.borrow_mut();
            settings.hud_show_clip_toasts = v;
            settings.save();
            hud.push_settings(crate::hud_manager::HudSettings {
                overlay_opacity: settings.hud_overlay_opacity,
                show_clip_toasts: v,
            });
        });
    }
    {
        let s = ctx.settings.clone();
        let cmd = ctx.cmd_tx.clone();
        ctx.app.on_setting_changed_input_volume(move |v| {
            let mut settings = s.borrow_mut();
            settings.input_volume = v;
            settings.save();
            let _ = cmd.send(Command::SetInputVolume { volume: v });
        });
    }
    {
        let s = ctx.settings.clone();
        ctx.app.on_setting_changed_sounds(move |v| {
            let mut settings = s.borrow_mut();
            settings.set_sound_settings(&v);
            settings.save();
            log::info!(
                "settings: sounds volume={:.2} voice={} streams={} chat={} clips={} crew={}",
                v.volume,
                v.voice,
                v.streams,
                v.chat,
                v.clips,
                v.crew
            );
        });
    }
    {
        let s = ctx.settings.clone();
        let cmd = ctx.cmd_tx.clone();
        ctx.app.on_setting_changed_output_volume(move |v| {
            let mut settings = s.borrow_mut();
            settings.output_volume = v;
            settings.save();
            let _ = cmd.send(Command::SetOutputVolume { volume: v });
        });
    }
    {
        let s = ctx.settings.clone();
        let cmd = ctx.cmd_tx.clone();
        ctx.app.on_setting_changed_noise_suppression(move |v| {
            let mut settings = s.borrow_mut();
            settings.noise_suppression = v;
            settings.save();
            let _ = cmd.send(Command::SetNoiseSuppression { enabled: v });
        });
    }
    {
        let s = ctx.settings.clone();
        let cmd = ctx.cmd_tx.clone();
        ctx.app.on_setting_changed_echo_cancellation(move |v| {
            let mut settings = s.borrow_mut();
            settings.echo_cancellation = v;
            settings.save();
            let _ = cmd.send(Command::SetEchoCancellation { enabled: v });
        });
    }
    {
        let s = ctx.settings.clone();
        let cmd = ctx.cmd_tx.clone();
        ctx.app.on_setting_changed_echo_suppression(move |v| {
            let mut settings = s.borrow_mut();
            settings.echo_suppression = v;
            settings.save();
            let _ = cmd.send(Command::SetEchoSuppression { enabled: v });
        });
    }
    {
        let s = ctx.settings.clone();
        let cmd = ctx.cmd_tx.clone();
        ctx.app.on_setting_changed_agc(move |v| {
            let mut settings = s.borrow_mut();
            settings.agc = v;
            settings.save();
            let _ = cmd.send(Command::SetAgc { enabled: v });
        });
    }
    {
        let s = ctx.settings.clone();
        let hk = ctx.hotkey_mgr.clone();
        let cmd = ctx.cmd_tx.clone();
        let app_weak = ctx.app.as_weak();
        ctx.app.on_setting_changed_input_mode(move |is_ptt| {
            let mut settings = s.borrow_mut();
            settings.input_mode = if is_ptt {
                "push_to_talk".into()
            } else {
                "voice_activity".into()
            };
            settings.save();
            hk.borrow().set_active(is_ptt);
            let _ = cmd.send(Command::SetPushToTalk { enabled: is_ptt });
            let current_deafened = app_weak
                .upgrade()
                .map(|app| app.get_deafened())
                .unwrap_or(false);
            let target_muted = is_ptt || current_deafened;
            // Mute when entering PTT (unmute on key press), unmute when leaving PTT
            let _ = cmd.send(Command::SetMute {
                muted: target_muted,
            });
            if let Some(app) = app_weak.upgrade() {
                let _ = cmd.send(Command::BroadcastMuteState {
                    muted: target_muted,
                    deafened: app.get_deafened(),
                });
            }
        });
    }
    {
        let s = ctx.settings.clone();
        let cmd = ctx.cmd_tx.clone();
        ctx.app.on_setting_changed_vad_threshold(move |v| {
            let mut settings = s.borrow_mut();
            settings.vad_threshold = v;
            settings.save();
            let _ = cmd.send(settings.input_sensitivity_command());
        });
    }
    {
        let s = ctx.settings.clone();
        let cmd = ctx.cmd_tx.clone();
        ctx.app.on_setting_changed_vad_auto(move |v| {
            let mut settings = s.borrow_mut();
            settings.vad_auto = v;
            settings.save();
            let _ = cmd.send(settings.input_sensitivity_command());
        });
    }
    {
        let s = ctx.settings.clone();
        let app_weak = ctx.app.as_weak();
        let hk = ctx.hotkey_mgr.clone();
        ctx.app
            .on_settings_ptt_key_captured(move |key_text, ctrl, alt, shift, meta| {
                if let Some((binding, label, raw_str)) =
                    platform::hotkeys::slint_key_to_ptt(key_text.as_str(), ctrl, alt, shift, meta)
                {
                    log::info!("PTT key registered: {} ({})", label, raw_str);
                    hk.borrow().register_ptt(binding);
                    let mut settings = s.borrow_mut();
                    settings.ptt_key = Some(raw_str);
                    settings.save();
                    if let Some(app) = app_weak.upgrade() {
                        app.set_settings_ptt_key_label(label.into());
                        app.set_settings_ptt_binding(false);
                    }
                } else {
                    log::debug!(
                        "Unmappable key, staying in binding mode: {:?}",
                        key_text.as_str()
                    );
                }
            });
    }
    {
        let s = ctx.settings.clone();
        let app_weak = ctx.app.as_weak();
        let hk = ctx.hotkey_mgr.clone();
        ctx.app
            .on_settings_clip_key_captured(move |key_text, ctrl, alt, shift, meta| {
                let Some(app) = app_weak.upgrade() else {
                    return;
                };
                let Some((binding, label, raw_str)) =
                    platform::hotkeys::slint_key_to_ptt(key_text.as_str(), ctrl, alt, shift, meta)
                else {
                    log::debug!(
                        "Unmappable key, staying in binding mode: {:?}",
                        key_text.as_str()
                    );
                    return;
                };
                app.set_settings_clip_binding(false);
                let mut settings = s.borrow_mut();
                // A key that another binding uses stays with it. The field
                // keeps the clip key it had.
                if let Some(other) = clip_key_taken_by(&settings, &raw_str) {
                    log::info!("Clip key refused, {other:?} uses it: {raw_str}");
                    app.set_settings_clip_key_warning(
                        other.warning(&app.global::<crate::Tr>(), &label),
                    );
                    return;
                }
                log::info!("Clip key registered: {} ({})", label, raw_str);
                hk.borrow().register_clip(Some(binding));
                settings.clip_key = Some(raw_str);
                settings.save();
                app.set_clip_key_label(label.into());
                app.set_settings_clip_key_warning("".into());
            });
    }
    // --- The stream key (specs/12-STREAMING.md section 11) ---
    {
        let s = ctx.settings.clone();
        let app_weak = ctx.app.as_weak();
        let hk = ctx.hotkey_mgr.clone();
        ctx.app
            .on_settings_stream_key_captured(move |key_text, ctrl, alt, shift, meta| {
                let Some(app) = app_weak.upgrade() else {
                    return;
                };
                let Some((binding, label, raw_str)) =
                    platform::hotkeys::slint_key_to_ptt(key_text.as_str(), ctrl, alt, shift, meta)
                else {
                    log::debug!(
                        "Unmappable key, staying in binding mode: {:?}",
                        key_text.as_str()
                    );
                    return;
                };
                app.set_settings_stream_binding(false);
                let mut settings = s.borrow_mut();
                // A key that another binding uses stays with it. The field
                // keeps the stream key it had.
                if let Some(other) = stream_key_taken_by(&settings, &raw_str) {
                    log::info!("Stream key refused, {other:?} uses it: {raw_str}");
                    app.set_settings_stream_key_warning(
                        other.warning(&app.global::<crate::Tr>(), &label),
                    );
                    return;
                }
                log::info!("Stream key registered: {} ({})", label, raw_str);
                hk.borrow().register_stream(Some(binding));
                settings.stream_key = Some(raw_str);
                settings.save();
                app.set_stream_key_label(label.into());
                app.set_settings_stream_key_warning("".into());
            });
    }
    // --- Game clips (CLIPS.md 15.10) ---
    {
        let s = ctx.settings.clone();
        let cmd = ctx.cmd_tx.clone();
        ctx.app.on_setting_changed_game_clips(move |v| {
            let mut settings = s.borrow_mut();
            settings.game_clips_enabled = v;
            settings.save();
            log::info!("[settings] game_clips_enabled = {}", v);
            let _ = cmd.send(settings.game_clips_command());
        });
    }
    {
        let s = ctx.settings.clone();
        let cmd = ctx.cmd_tx.clone();
        let app_weak = ctx.app.as_weak();
        ctx.app.on_setting_changed_game_clip_quality(move |id| {
            let Some(quality) = mello_core::events::GameClipQuality::parse(id.as_str()) else {
                log::warn!("[settings] unknown game clip quality {:?}", id.as_str());
                return;
            };
            let mut settings = s.borrow_mut();
            settings.game_clip_quality = quality.as_str().to_string();
            settings.save();
            log::info!("[settings] game_clip_quality = {}", quality.as_str());
            let _ = cmd.send(settings.game_clips_command());
            if let Some(app) = app_weak.upgrade() {
                app.set_settings_game_clip_quality(quality.as_str().into());
                app.set_settings_game_clip_quality_name(game_clip_quality_name(
                    &app.global::<crate::Tr>(),
                    quality,
                ));
            }
        });
    }
    {
        let s = ctx.settings.clone();
        let app_weak = ctx.app.as_weak();
        let hk = ctx.hotkey_mgr.clone();
        let cmd = ctx.cmd_tx.clone();
        let hud = ctx.hud_manager.clone();
        let fg = ctx.fg_monitor.clone();
        let started_with_language = started_with_language.clone();
        ctx.app.on_settings_reset_defaults(move || {
            let defaults = Settings::default();
            let language_changed = s.borrow().language != defaults.language;
            let current_deafened = app_weak
                .upgrade()
                .map(|app| app.get_deafened())
                .unwrap_or(false);
            let target_muted = defaults.input_mode == "push_to_talk" || current_deafened;
            *s.borrow_mut() = defaults.clone();
            s.borrow().save();
            hk.borrow().unregister_ptt();
            hk.borrow().register_clip(clip_binding(&defaults));
            hk.borrow().register_stream(stream_binding(&defaults));
            hk.borrow()
                .set_active(defaults.input_mode == "push_to_talk");
            let _ = cmd.send(defaults.game_clips_command());

            let _ = cmd.send(Command::SetInputVolume {
                volume: defaults.input_volume,
            });
            let _ = cmd.send(Command::SetOutputVolume {
                volume: defaults.output_volume,
            });
            let _ = cmd.send(Command::SetNoiseSuppression {
                enabled: defaults.noise_suppression,
            });
            let _ = cmd.send(Command::SetEchoCancellation {
                enabled: defaults.echo_cancellation,
            });
            let _ = cmd.send(Command::SetEchoSuppression {
                enabled: defaults.echo_suppression,
            });
            let _ = cmd.send(Command::SetAgc {
                enabled: defaults.agc,
            });
            let _ = cmd.send(defaults.input_sensitivity_command());
            let _ = cmd.send(Command::SetPushToTalk {
                enabled: defaults.input_mode == "push_to_talk",
            });
            let _ = cmd.send(Command::SetMute {
                muted: target_muted,
            });
            if language_changed {
                let _ = cmd.send(Command::SetAccountLanguage {
                    lang_tag: crate::locale::language_for_setting(&defaults.language),
                });
            }

            fg.borrow_mut().set_hud_enabled(defaults.hud_enabled);
            hud.push_settings(crate::hud_manager::HudSettings {
                overlay_opacity: defaults.hud_overlay_opacity,
                show_clip_toasts: defaults.hud_show_clip_toasts,
            });
            if !defaults.hud_enabled {
                hud.shutdown();
            }

            if let Some(app) = app_weak.upgrade() {
                app.set_settings_start_on_boot(defaults.start_on_boot);
                app.set_settings_start_minimized(defaults.start_minimized);
                app.set_settings_close_to_tray(defaults.close_to_tray);
                app.set_settings_auto_connect(defaults.auto_connect);
                app.set_settings_minimize_on_join(defaults.minimize_on_join);
                app.set_settings_hw_acceleration(defaults.hardware_acceleration);
                app.set_settings_cursor(defaults.cursor.as_str().into());
                crate::cursor::apply(&app, &defaults.cursor);
                app.set_settings_openh264_enabled(defaults.openh264_enabled);
                app.set_settings_input_volume(defaults.input_volume);
                app.set_settings_output_volume(defaults.output_volume);
                app.set_settings_sounds(defaults.sound_settings());
                app.set_settings_noise_suppression(defaults.noise_suppression);
                app.set_settings_echo_cancellation(defaults.echo_cancellation);
                app.set_settings_echo_suppression(defaults.echo_suppression);
                app.set_settings_agc(defaults.agc);
                app.set_settings_ptt_mode(defaults.input_mode == "push_to_talk");
                app.set_settings_vad_threshold(defaults.vad_threshold);
                app.set_settings_vad_auto(defaults.vad_auto);
                app.set_settings_ptt_key_label("".into());
                app.set_clip_key_label(clip_key_label(&defaults).into());
                app.set_settings_clip_key_warning("".into());
                show_game_clip_settings(&app, &defaults);
                show_stream_key_settings(&app, &defaults);
                show_language_settings(&app, &defaults, &started_with_language);
                app.set_settings_hud_enabled(defaults.hud_enabled);
                app.set_settings_hud_overlay_opacity(defaults.hud_overlay_opacity);
                app.set_settings_hud_clip_toasts(defaults.hud_show_clip_toasts);

                let _ = cmd.send(Command::BroadcastMuteState {
                    muted: target_muted,
                    deafened: app.get_deafened(),
                });
            }
            if let Err(e) = crate::autolaunch::set_start_on_boot(defaults.start_on_boot) {
                log::warn!("Failed to reset auto-launch: {}", e);
            }
        });
    }

    // --- Debug toggle ---
    {
        let cmd = ctx.cmd_tx.clone();
        let app_weak = ctx.app.as_weak();
        ctx.app.on_debug_toggled(move || {
            if let Some(app) = app_weak.upgrade() {
                let enabled = app.get_debug_open();
                let _ = cmd.send(Command::SetDebugMode { enabled });
            }
        });
    }

    // --- Profile settings callbacks ---
    {
        let prof_st = ctx.profile_avatar_state.clone();
        let app_weak = ctx.app.as_weak();
        ctx.app.on_profile_avatar_clicked(move |idx| {
            let idx_usize = idx as usize;
            let already_selected = prof_st.lock().unwrap().selected_slot == Some(idx_usize);

            if already_selected {
                prof_st.lock().unwrap().selected_slot = None;
                if let Some(app) = app_weak.upgrade() {
                    app.set_profile_selected_avatar(-1);
                }
            } else {
                prof_st.lock().unwrap().selected_slot = Some(idx_usize);
                if let Some(app) = app_weak.upgrade() {
                    app.set_profile_selected_avatar(idx);
                }
            }
        });
    }
    {
        let prof_st = ctx.profile_avatar_state.clone();
        let app_weak = ctx.app.as_weak();
        let cmd = ctx.cmd_tx.clone();
        ctx.app.on_profile_use_avatar(move |slot| {
            let st = prof_st.lock().unwrap();
            let (avatar_data, avatar_format, avatar_style, avatar_seed) =
                collect_avatar_data(&st, slot);
            drop(st);

            if let Some(app) = app_weak.upgrade() {
                let nickname = app.get_profile_nickname_value().to_string();
                let _ = cmd.send(Command::UpdateProfile {
                    display_name: nickname,
                    avatar_data,
                    avatar_format,
                    avatar_style,
                    avatar_seed,
                });
            }
        });
    }
    {
        let prof_st = ctx.profile_avatar_state.clone();
        let app_weak = ctx.app.as_weak();
        let rt_h = ctx.rt.clone();
        ctx.app.on_profile_reroll(move || {
            {
                let mut st = prof_st.lock().unwrap();
                st.roll_counter += 1;
                st.selected_slot = None;
                for i in 0..7 {
                    st.slots[i].svg_data = None;
                }
            }
            if let Some(app) = app_weak.upgrade() {
                app.set_profile_selected_avatar(-1);
                for i in 0..7 {
                    match i {
                        0 => app.set_profile_avatar_loaded_0(false),
                        1 => app.set_profile_avatar_loaded_1(false),
                        2 => app.set_profile_avatar_loaded_2(false),
                        3 => app.set_profile_avatar_loaded_3(false),
                        4 => app.set_profile_avatar_loaded_4(false),
                        5 => app.set_profile_avatar_loaded_5(false),
                        6 => app.set_profile_avatar_loaded_6(false),
                        _ => {}
                    }
                }
                load_profile_avatar_grid(app.as_weak(), &prof_st, &rt_h);
            }
        });
    }
    {
        let prof_st = ctx.profile_avatar_state.clone();
        let app_weak = ctx.app.as_weak();
        ctx.app.on_profile_upload_clicked(move || {
            let dialog = rfd::FileDialog::new()
                .add_filter(
                    super::images_filter(&app_weak),
                    &["png", "jpg", "jpeg", "webp"],
                )
                .pick_file();
            if let Some(path) = dialog {
                match image::open(&path) {
                    Ok(img) => {
                        let resized =
                            img.resize_to_fill(256, 256, image::imageops::FilterType::CatmullRom);
                        let rgba = resized.to_rgba8();
                        let (w, h) = (rgba.width(), rgba.height());
                        let raw = rgba.into_raw();
                        {
                            let mut st = prof_st.lock().unwrap();
                            st.upload_data = Some(raw.clone());
                            st.selected_slot = Some(7);
                        }
                        let buf = slint::SharedPixelBuffer::<slint::Rgba8Pixel>::clone_from_slice(
                            &raw, w, h,
                        );
                        let slint_img = slint::Image::from_rgba8(buf);
                        if let Some(app) = app_weak.upgrade() {
                            app.set_profile_upload_preview(slint_img);
                            app.set_profile_has_upload(true);
                            app.set_profile_selected_avatar(7);
                        }
                    }
                    Err(e) => {
                        log::error!("[profile] failed to open image: {}", e);
                    }
                }
            }
        });
    }
    {
        let cmd = ctx.cmd_tx.clone();
        let app_weak = ctx.app.as_weak();
        ctx.app.on_profile_nickname_accepted(move |name| {
            let nickname = name.to_string();
            if nickname.is_empty() {
                return;
            }
            let _ = cmd.send(Command::UpdateProfile {
                display_name: nickname,
                avatar_data: None,
                avatar_format: None,
                avatar_style: None,
                avatar_seed: None,
            });
            if let Some(app) = app_weak.upgrade() {
                app.set_settings_show_saved(true);
            }
        });
    }
    {
        let prof_st = ctx.profile_avatar_state.clone();
        let app_weak = ctx.app.as_weak();
        let rt_h = ctx.rt.clone();
        ctx.app.on_profile_expand_grid(move || {
            let st = prof_st.lock().unwrap();
            let already_loaded = st.slots[0].svg_data.is_some();
            drop(st);
            if !already_loaded {
                if let Some(app) = app_weak.upgrade() {
                    load_profile_avatar_grid(app.as_weak(), &prof_st, &rt_h);
                }
            }
        });
    }
}

fn load_profile_avatar_grid(
    app_weak: slint::Weak<crate::MainWindow>,
    state: &std::sync::Arc<std::sync::Mutex<avatar::AvatarGridState>>,
    rt: &tokio::runtime::Handle,
) {
    log::info!("[profile] loading avatar grid for settings");
    let http = reqwest::Client::new();
    for i in 0..7usize {
        let style = avatar::AvatarGridState::pick_random_style().to_string();
        let seed = state.lock().unwrap().make_seed(i);
        {
            let mut s = state.lock().unwrap();
            s.slots[i].style = style.clone();
            s.slots[i].seed = seed.clone();
        }
        let app_weak = app_weak.clone();
        let http = http.clone();
        let state_clone = state.clone();
        rt.spawn(async move {
            match avatar::fetch_and_rasterize(&http, &style, &seed).await {
                Some((svg_data, rgba)) => {
                    state_clone.lock().unwrap().slots[i].svg_data = Some(svg_data);
                    let _ = slint::invoke_from_event_loop(move || {
                        let image =
                            avatar::rgba_to_image(&rgba, avatar::RENDER_SIZE, avatar::RENDER_SIZE);
                        let Some(app) = app_weak.upgrade() else {
                            return;
                        };
                        match i {
                            0 => {
                                app.set_profile_avatar_0(image.clone());
                                app.set_profile_avatar_loaded_0(true);
                            }
                            1 => {
                                app.set_profile_avatar_1(image.clone());
                                app.set_profile_avatar_loaded_1(true);
                            }
                            2 => {
                                app.set_profile_avatar_2(image.clone());
                                app.set_profile_avatar_loaded_2(true);
                            }
                            3 => {
                                app.set_profile_avatar_3(image.clone());
                                app.set_profile_avatar_loaded_3(true);
                            }
                            4 => {
                                app.set_profile_avatar_4(image.clone());
                                app.set_profile_avatar_loaded_4(true);
                            }
                            5 => {
                                app.set_profile_avatar_5(image.clone());
                                app.set_profile_avatar_loaded_5(true);
                            }
                            6 => {
                                app.set_profile_avatar_6(image.clone());
                                app.set_profile_avatar_loaded_6(true);
                            }
                            _ => {}
                        }
                    });
                }
                None => {
                    log::warn!("[profile] avatar slot {} fetch failed", i);
                }
            }
        });
    }
}

fn collect_avatar_data(
    st: &avatar::AvatarGridState,
    slot: i32,
) -> (
    Option<String>,
    Option<String>,
    Option<String>,
    Option<String>,
) {
    if (0..=6).contains(&slot) {
        let idx = slot as usize;
        if let Some(ref svg) = st.slots[idx].svg_data {
            (
                Some(svg.clone()),
                Some("svg".to_string()),
                Some(st.slots[idx].style.clone()),
                Some(st.slots[idx].seed.clone()),
            )
        } else {
            (None, None, None, None)
        }
    } else if slot == 7 {
        if let Some(ref raw) = st.upload_data {
            use base64::Engine;
            let mut png_buf = Vec::new();
            let encoder = image::codecs::png::PngEncoder::new(&mut png_buf);
            image::ImageEncoder::write_image(
                encoder,
                raw,
                256,
                256,
                image::ExtendedColorType::Rgba8,
            )
            .ok();
            let b64 = base64::engine::general_purpose::STANDARD.encode(&png_buf);
            (Some(b64), Some("png".to_string()), None, None)
        } else {
            (None, None, None, None)
        }
    } else {
        (None, None, None, None)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_key_warnings_and_qualities_read_in_english() {
        let tr = crate::l10n_format::test_tr();
        assert_eq!(
            KeyOwner::PushToTalk.warning(tr, "V").as_str(),
            "Push-to-talk uses V. Pick another key."
        );
        assert_eq!(
            KeyOwner::StreamKey.warning(tr, "F9").as_str(),
            "Stream key uses F9. Pick another key."
        );
        assert_eq!(
            game_clip_quality_name(tr, mello_core::events::GameClipQuality::P720Fps30).as_str(),
            "720p, 30 fps"
        );
    }

    /// Under the pseudo language a warning changes and keeps the key.
    #[cfg(debug_assertions)]
    #[test]
    fn a_key_warning_follows_the_ui_language() {
        use crate::build_l10n::{pseudo, PSEUDO};
        let tr = crate::l10n_format::test_tr();
        crate::locale::select(PSEUDO).expect("select qps");
        let text = KeyOwner::Clip.warning(tr, "F8");
        crate::locale::select_source_language();
        assert_eq!(
            text.as_str(),
            pseudo("Clip uses {}. Pick another key.").replace("{}", "F8")
        );
        assert_ne!(text.as_str(), "Clip uses F8. Pick another key.");
    }
}
