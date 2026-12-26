use super::browser_flow::{Credential, FlowIntent, FlowOutcome, FlowStart, SocialProvider};
use crate::events::{AuthFailure, Event};
use crate::oauth::OAuthError;
use crate::presence::PresenceStatus;
use crate::session;

/// What a restore does with the saved refresh token.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum SavedSession {
    Keep,
    Clear,
}

/// Only a refresh token that the server refused clears the saved session. A
/// transport error, a 5xx or a failed account read after a good refresh
/// keeps it for the next try.
fn saved_session_after(error: &crate::Error) -> SavedSession {
    match error {
        crate::Error::RefreshRejected(_) => SavedSession::Clear,
        _ => SavedSession::Keep,
    }
}

/// Why a browser flow ended without an identity.
fn flow_failure_reason(provider: SocialProvider, error: &OAuthError) -> AuthFailure {
    let label = provider.label().to_string();
    match error {
        OAuthError::Cancelled => AuthFailure::Cancelled(label),
        other => AuthFailure::ProviderFailed {
            provider: label,
            detail: other.to_string(),
        },
    }
}

impl super::Client {
    pub(super) async fn handle_device_auth(&mut self, device_id: &str) {
        match self.nakama.authenticate_device(device_id).await {
            Ok((user, created)) => {
                log::info!(
                    "Device auth succeeded for {} (created={})",
                    user.id,
                    created
                );
                if let Some(rt) = self.nakama.refresh_token() {
                    let _ = session::save(rt);
                }
                if let Err(e) = self.nakama.connect_ws(self.event_tx.clone()).await {
                    log::error!("WebSocket connect failed after device auth: {}", e);
                }
                self.on_connected().await;
                let _ = self.event_tx.send(Event::DeviceAuthed { user, created });
            }
            Err(e) => {
                log::error!("Device auth failed: {}", e);
                let _ = self.event_tx.send(Event::LoginFailed {
                    reason: AuthFailure::Server(e.to_string()),
                });
            }
        }
    }

    pub(super) async fn handle_restore(&mut self) {
        let token = match session::load() {
            Some(t) => {
                log::info!("Found stored refresh token, attempting restore...");
                t
            }
            None => {
                log::info!("No stored session found");
                let _ = self.event_tx.send(Event::LoginFailed {
                    reason: AuthFailure::NoSession,
                });
                return;
            }
        };

        if self.restore_session(&token).await == SavedSession::Clear {
            session::clear();
        }
    }

    /// Restores the session from a saved refresh token and sends the result
    /// as events. It returns what to do with the saved session, so a test
    /// can run it without the OS keyring. Only a refresh token that the
    /// server refuses clears it. A lock-screen action with a bad network
    /// must not sign the user out.
    pub(super) async fn restore_session(&mut self, token: &str) -> SavedSession {
        let _ = self.event_tx.send(Event::Restoring);

        match self.nakama.refresh_session(token).await {
            Ok(user) => {
                log::info!("Session restored for {}", user.display_name);

                if let Some(new_rt) = self.nakama.refresh_token() {
                    let _ = session::save(new_rt);
                }

                if let Err(e) = self.nakama.connect_ws(self.event_tx.clone()).await {
                    // The token is good. The next start or retry can use it.
                    log::warn!("WebSocket connect failed on restore ({}), session kept", e);
                    let _ = self.event_tx.send(Event::LoginFailed {
                        reason: AuthFailure::Socket(e.to_string()),
                    });
                    return SavedSession::Keep;
                }

                self.on_connected().await;
                let _ = self.event_tx.send(Event::LoggedIn { user });
                self.load_crews().await;
                SavedSession::Keep
            }
            Err(e) => {
                let saved = saved_session_after(&e);
                let outcome = match saved {
                    SavedSession::Keep => "session kept",
                    SavedSession::Clear => "session cleared",
                };
                log::warn!("Session restore failed ({}), {}", e, outcome);
                let _ = self.event_tx.send(Event::LoginFailed {
                    reason: AuthFailure::NoSession,
                });
                saved
            }
        }
    }

    pub(super) async fn handle_login(&mut self, email: &str, password: &str) {
        match self.nakama.login_email(email, password).await {
            Ok(user) => {
                log::info!("Logged in as {} ({})", user.display_name, user.tag);

                match self.nakama.refresh_token() {
                    Some(rt) => {
                        log::info!("Saving refresh token to keyring");
                        if let Err(e) = session::save(rt) {
                            log::warn!("Failed to save session: {}", e);
                        }
                    }
                    None => {
                        log::warn!("No refresh token returned by server");
                    }
                }

                if let Err(e) = self.nakama.connect_ws(self.event_tx.clone()).await {
                    log::error!("WebSocket connect failed: {}", e);
                    let _ = self.event_tx.send(Event::LoginFailed {
                        reason: AuthFailure::Socket(e.to_string()),
                    });
                    return;
                }

                self.on_connected().await;
                let _ = self.event_tx.send(Event::LoggedIn { user });
                self.load_crews().await;
            }
            Err(e) => {
                log::error!("Login failed: {}", e);
                let _ = self.event_tx.send(Event::LoginFailed {
                    reason: AuthFailure::Server(e.to_string()),
                });
            }
        }
    }

    pub(super) async fn handle_logout(&mut self) {
        // A browser flow that ends after logout must not sign in or link.
        self.browser_flows.cancel();
        // The next user on this device must not upload this user's clips.
        self.stop_clip_uploads();

        // Needs the session, so it runs before anything clears it. Otherwise the
        // next user on this device receives this user's mention pushes.
        self.unregister_push_token_on_logout().await;

        // Notify server we're going offline
        if let Err(e) = self
            .nakama
            .presence_update(&PresenceStatus::Offline, None)
            .await
        {
            log::warn!("Failed to set offline presence on logout: {}", e);
        }

        // Leave voice (local + server-side)
        self.sfu_leave_if_connected().await;
        if let Some(crew_id) = self.nakama.active_crew_id().map(String::from) {
            if let Err(e) = self.nakama.voice_leave(&crew_id).await {
                log::warn!("Failed to voice_leave RPC on logout: {}", e);
            }
        }
        self.voice.leave_voice();
        // The next user on this device has their own blocked list: the peer
        // volumes of this one go back to unity.
        for id in self.nakama.blocked().ids() {
            self.voice.set_peer_volume(&id, 1.0);
        }
        self.nakama.blocked().clear();
        // Drop client-level voice state so the voice tick's SFU reconnect
        // scheduler can't try to rejoin the old channel after logout.
        self.last_voice_channel = None;
        self.sfu_voice_reconnect = None;
        self.voice_join_grant = None;
        // The next user measures the regions at their own login.
        self.region_measurer = None;
        if let Ok(mut ranking) = self.sfu_regions.lock() {
            *ranking = Default::default();
        }
        let _ = self.event_tx.send(Event::VoiceStateChanged {
            in_call: false,
            transport: crate::voice::VoiceMode::Disconnected,
        });

        session::clear();
        if let Err(e) = self.nakama.leave_crew_channel().await {
            log::warn!("Leave channel on logout: {}", e);
        }
        // Close the realtime socket and drop in-memory auth so the reconnect
        // supervisor stays inert until the next login (otherwise it would
        // immediately rebuild the just-closed socket).
        self.nakama.clear_session();
        // The next login may be another account: its server document is not
        // the one this report hash describes.
        self.library_reporter.reset_for_account();
        log::info!("Logged out, session cleared");
    }

    /// Delete the account server-side, then tear down the local session.
    ///
    /// Irreversible. The release smoke test drives this so each run removes the
    /// throwaway account it created; without it every release leaves one behind
    /// and `admin_dashboard_stats` slowly overstates `users_total`.
    ///
    /// On failure the session is left intact — the account still exists, so
    /// clearing it locally would only hide the leak.
    pub(super) async fn handle_delete_account(&mut self) {
        if let Err(e) = self.nakama.delete_account().await {
            log::error!("[auth] failed to delete account: {}", e);
            let _ = self.event_tx.send(account_delete_failed(&e));
            return;
        }

        // The account is gone; every socket and cached session below now refers
        // to a user the server no longer knows. Reuse the logout teardown so
        // the reconnect supervisor does not try to rebuild them.
        self.handle_logout().await;

        log::info!("[auth] account deleted");
        let _ = self.event_tx.send(Event::AccountDeleted);
    }

    /// Start a browser sign-in or link, and return at once (#88).
    ///
    /// The flow runs on its own thread. The loop keeps handling commands and
    /// voice ticks, and `on_browser_flow_finished` completes the flow. A
    /// second request for the same provider and intent opens the browser
    /// again at the waiting flow (#100). Another provider or intent stops the
    /// waiting flow and starts the new one.
    pub(super) fn start_browser_flow(&mut self, provider: SocialProvider, intent: FlowIntent) {
        let label = provider.label();
        let Some(client_id) = provider.client_id(self.nakama.config()) else {
            log::warn!("[auth] {} client id not configured", label);
            self.send_flow_failure(intent, AuthFailure::NotConfigured(label.to_string()));
            return;
        };
        let start = self.browser_flows.start(provider, intent, move |cancel| {
            provider.run(&client_id, cancel)
        });
        if let FlowStart::ReopenFailed(error) = start {
            log::warn!("[auth] {} browser did not open again: {}", label, error);
            self.send_flow_failure(intent, flow_failure_reason(provider, &error));
        }
    }

    /// Complete a browser flow with its outcome: sign in, or link.
    pub(super) async fn on_browser_flow_finished(&mut self, outcome: FlowOutcome) {
        let FlowOutcome {
            provider,
            intent,
            result,
        } = outcome;
        let label = provider.label();

        let credential = match result {
            Ok(Ok(credential)) => credential,
            Ok(Err(OAuthError::Aborted)) => {
                // The app stopped it (logout, shutdown). Nobody waits for a reason.
                log::info!("[auth] {} browser flow stopped by the app", label);
                return;
            }
            Ok(Err(OAuthError::Cancelled)) => {
                log::info!("[auth] {} browser flow cancelled by the user", label);
                self.send_flow_failure(
                    intent,
                    flow_failure_reason(provider, &OAuthError::Cancelled),
                );
                return;
            }
            Ok(Err(e)) => {
                log::error!("[auth] {} browser flow failed: {}", label, e);
                self.send_flow_failure(intent, flow_failure_reason(provider, &e));
                return;
            }
            Err(e) => {
                log::error!("[auth] {} browser flow task panicked: {}", label, e);
                self.send_flow_failure(intent, AuthFailure::Unexpected(label.to_string()));
                return;
            }
        };

        // Google returns a code: exchange it for the id_token here.
        let token = match credential {
            Credential::GoogleCode { code, verifier } => {
                match self.nakama.google_exchange_code(&code, &verifier).await {
                    Ok(id_token) => id_token,
                    Err(e) => {
                        log::error!("[auth] Google token exchange failed: {}", e);
                        self.send_flow_failure(intent, AuthFailure::Server(e.to_string()));
                        return;
                    }
                }
            }
            Credential::Token(token) => token,
        };

        match (intent, provider.custom_id()) {
            (FlowIntent::SignIn, None) => match self.nakama.authenticate_google(&token).await {
                Ok(user) => self.on_social_login(user).await,
                Err(e) => {
                    log::error!("[auth] Google Nakama auth failed: {}", e);
                    self.send_flow_failure(intent, AuthFailure::Server(e.to_string()));
                }
            },
            (FlowIntent::SignIn, Some(custom_id)) => {
                match self.nakama.authenticate_custom(&token, custom_id).await {
                    Ok(user) => self.on_social_login(user).await,
                    Err(e) => {
                        log::error!("[auth] {} Nakama auth failed: {}", label, e);
                        self.send_flow_failure(intent, AuthFailure::Server(e.to_string()));
                    }
                }
            }
            (FlowIntent::Link, None) => self.link_or_switch_google(&token).await,
            (FlowIntent::Link, Some(custom_id)) => {
                self.link_or_switch(&token, custom_id, label).await
            }
        }
    }

    /// Report a failed sign-in or link to the screen that started it.
    fn send_flow_failure(&self, intent: FlowIntent, reason: AuthFailure) {
        let event = match intent {
            FlowIntent::SignIn => Event::LoginFailed { reason },
            FlowIntent::Link => Event::SocialLinkFailed { reason },
        };
        let _ = self.event_tx.send(event);
    }

    /// Authenticate with an Apple identity token captured natively on the client.
    /// Unlike Google/Discord there's no in-core browser flow — the token arrives
    /// in the command. An empty token means the platform has no native flow (desktop).
    pub(super) async fn handle_auth_apple(&mut self, identity_token: &str) {
        if identity_token.is_empty() {
            log::warn!("[auth] Apple auth: no identity token (unsupported on this platform)");
            let _ = self.event_tx.send(Event::LoginFailed {
                reason: AuthFailure::NotAvailable("Apple".into()),
            });
            return;
        }

        match self.nakama.authenticate_apple(identity_token).await {
            Ok(user) => self.on_social_login(user).await,
            Err(e) => {
                log::error!("[auth] Apple Nakama auth failed: {}", e);
                let _ = self.event_tx.send(Event::LoginFailed {
                    reason: AuthFailure::Server(e.to_string()),
                });
            }
        }
    }

    /// Authenticate (login or create) with a Google id_token captured natively on
    /// the client (iOS login screen). Sign-in counterpart to `handle_link_google_token`.
    pub(super) async fn handle_auth_google_token(&mut self, id_token: &str) {
        if id_token.is_empty() {
            let _ = self.event_tx.send(Event::LoginFailed {
                reason: AuthFailure::NoToken("Google".into()),
            });
            return;
        }
        match self.nakama.authenticate_google(id_token).await {
            Ok(user) => self.on_social_login(user).await,
            Err(e) => {
                log::error!("[auth] Google Nakama auth failed: {}", e);
                let _ = self.event_tx.send(Event::LoginFailed {
                    reason: AuthFailure::Server(e.to_string()),
                });
            }
        }
    }

    /// Authenticate (login or create) with a custom-provider token (Discord/Twitch)
    /// captured natively on the client. Sign-in counterpart to `handle_link_custom_token`.
    pub(super) async fn handle_auth_custom_token(&mut self, token: &str, provider: &str) {
        if token.is_empty() {
            let _ = self.event_tx.send(Event::LoginFailed {
                reason: AuthFailure::NoToken(provider.to_string()),
            });
            return;
        }
        match self.nakama.authenticate_custom(token, provider).await {
            Ok(user) => self.on_social_login(user).await,
            Err(e) => {
                log::error!("[auth] {} Nakama auth failed: {}", provider, e);
                let _ = self.event_tx.send(Event::LoginFailed {
                    reason: AuthFailure::Server(e.to_string()),
                });
            }
        }
    }

    /// Shared post-auth flow for social logins (same as handle_login success path).
    pub(super) async fn on_social_login(&mut self, user: crate::events::User) {
        log::info!(
            "[auth] Social login success: {} ({})",
            user.display_name,
            user.tag
        );

        match self.nakama.refresh_token() {
            Some(rt) => {
                if let Err(e) = session::save(rt) {
                    log::warn!("Failed to save session: {}", e);
                }
            }
            None => {
                log::warn!("No refresh token returned by server");
            }
        }

        if let Err(e) = self.nakama.connect_ws(self.event_tx.clone()).await {
            log::error!("WebSocket connect failed: {}", e);
            let _ = self.event_tx.send(Event::LoginFailed {
                reason: AuthFailure::Socket(e.to_string()),
            });
            return;
        }

        self.on_connected().await;
        let _ = self.event_tx.send(Event::LoggedIn { user });
        self.load_crews().await;
    }

    pub(super) async fn handle_link_email(&mut self, email: &str, password: &str) {
        match self.nakama.link_email(email, password).await {
            Ok(()) => {
                log::info!("Email linked successfully");
                let _ = self.event_tx.send(Event::EmailLinked);
            }
            Err(e) => {
                log::error!("Email link failed: {}", e);
                let _ = self.event_tx.send(Event::EmailLinkFailed {
                    reason: AuthFailure::Server(e.to_string()),
                });
            }
        }
    }

    /// Attach a Google identity (an id_token from the browser flow) to the
    /// current account. Falls back to signing in when that identity already
    /// belongs to another account, like `link_or_switch`.
    async fn link_or_switch_google(&mut self, id_token: &str) {
        match self.nakama.link_google(id_token).await {
            Ok(()) => {
                log::info!("[auth] Google identity linked to device account");
                let _ = self.event_tx.send(Event::SocialLinked);
            }
            Err(e) if e.to_string().contains("already in use") => {
                log::info!("[auth] Google already linked elsewhere, falling back to authenticate");
                match self.nakama.authenticate_google(id_token).await {
                    Ok(user) => self.on_social_login(user).await,
                    Err(e2) => {
                        log::error!("[auth] Google authenticate fallback failed: {}", e2);
                        let _ = self.event_tx.send(Event::SocialLinkFailed {
                            reason: AuthFailure::Server(e2.to_string()),
                        });
                    }
                }
            }
            Err(e) => {
                log::error!("[auth] Google link failed: {}", e);
                let _ = self.event_tx.send(Event::SocialLinkFailed {
                    reason: AuthFailure::Server(e.to_string()),
                });
            }
        }
    }

    /// Attach a custom-provider identity to the current account, falling back to
    /// signing in when that identity already belongs to another account.
    ///
    /// Shared by Discord, Steam and Twitch. The fallback matters: without it a returning user who reinstalled
    /// would be told their own identity is "already in use" and be stuck.
    async fn link_or_switch(&mut self, token: &str, provider: &str, label: &str) {
        match self.nakama.link_custom(token, provider).await {
            Ok(()) => {
                log::info!("[auth] {} identity linked to device account", label);
                let _ = self.event_tx.send(Event::SocialLinked);
            }
            Err(e) if e.to_string().contains("already in use") => {
                log::info!(
                    "[auth] {} already linked elsewhere, falling back to authenticate",
                    label
                );
                match self.nakama.authenticate_custom(token, provider).await {
                    Ok(user) => self.on_social_login(user).await,
                    Err(e2) => {
                        log::error!("[auth] {} authenticate fallback failed: {}", label, e2);
                        let _ = self.event_tx.send(Event::SocialLinkFailed {
                            reason: AuthFailure::Server(e2.to_string()),
                        });
                    }
                }
            }
            Err(e) => {
                log::error!("[auth] {} link failed: {}", label, e);
                let _ = self.event_tx.send(Event::SocialLinkFailed {
                    reason: AuthFailure::Server(e.to_string()),
                });
            }
        }
    }

    /// Link an Apple identity (native token) to the current session. Falls back to
    /// authenticate if the identity is already attached to another account — same
    /// shape as Google/Discord linking.
    pub(super) async fn handle_link_apple(&mut self, identity_token: &str) {
        if identity_token.is_empty() {
            log::warn!("[auth] Apple link: no identity token (unsupported on this platform)");
            let _ = self.event_tx.send(Event::SocialLinkFailed {
                reason: AuthFailure::NotAvailable("Apple".into()),
            });
            return;
        }

        match self.nakama.link_apple(identity_token).await {
            Ok(()) => {
                log::info!("[auth] Apple identity linked to account");
                let _ = self.event_tx.send(Event::SocialLinked);
            }
            Err(e) if e.to_string().contains("already in use") => {
                log::info!("[auth] Apple already linked elsewhere, falling back to authenticate");
                match self.nakama.authenticate_apple(identity_token).await {
                    Ok(user) => self.on_social_login(user).await,
                    Err(e2) => {
                        log::error!("[auth] Apple authenticate fallback failed: {}", e2);
                        let _ = self.event_tx.send(Event::SocialLinkFailed {
                            reason: AuthFailure::Server(e2.to_string()),
                        });
                    }
                }
            }
            Err(e) => {
                log::error!("[auth] Apple link failed: {}", e);
                let _ = self.event_tx.send(Event::SocialLinkFailed {
                    reason: AuthFailure::Server(e.to_string()),
                });
            }
        }
    }

    /// Link a Google identity from a natively-obtained id_token (iOS). Same shape
    /// as `handle_link_google` minus the in-core browser flow.
    pub(super) async fn handle_link_google_token(&mut self, id_token: &str) {
        if id_token.is_empty() {
            let _ = self.event_tx.send(Event::SocialLinkFailed {
                reason: AuthFailure::NoToken("Google".into()),
            });
            return;
        }
        match self.nakama.link_google(id_token).await {
            Ok(()) => {
                log::info!("[auth] Google identity linked to account");
                let _ = self.event_tx.send(Event::SocialLinked);
            }
            Err(e) if e.to_string().contains("already in use") => {
                log::info!("[auth] Google already linked elsewhere, falling back to authenticate");
                match self.nakama.authenticate_google(id_token).await {
                    Ok(user) => self.on_social_login(user).await,
                    Err(e2) => {
                        let _ = self.event_tx.send(Event::SocialLinkFailed {
                            reason: AuthFailure::Server(e2.to_string()),
                        });
                    }
                }
            }
            Err(e) => {
                log::error!("[auth] Google link failed: {}", e);
                let _ = self.event_tx.send(Event::SocialLinkFailed {
                    reason: AuthFailure::Server(e.to_string()),
                });
            }
        }
    }

    /// Link a custom-provider identity (Discord, Twitch) from a natively-obtained
    /// token (iOS). Same shape as `handle_link_discord` minus the browser flow.
    pub(super) async fn handle_link_custom_token(&mut self, token: &str, provider: &str) {
        if token.is_empty() {
            let _ = self.event_tx.send(Event::SocialLinkFailed {
                reason: AuthFailure::NoToken(provider.to_string()),
            });
            return;
        }
        match self.nakama.link_custom(token, provider).await {
            Ok(()) => {
                log::info!("[auth] {} identity linked to account", provider);
                let _ = self.event_tx.send(Event::SocialLinked);
            }
            Err(e) if e.to_string().contains("already in use") => {
                log::info!(
                    "[auth] {} already linked elsewhere, falling back to authenticate",
                    provider
                );
                match self.nakama.authenticate_custom(token, provider).await {
                    Ok(user) => self.on_social_login(user).await,
                    Err(e2) => {
                        let _ = self.event_tx.send(Event::SocialLinkFailed {
                            reason: AuthFailure::Server(e2.to_string()),
                        });
                    }
                }
            }
            Err(e) => {
                log::error!("[auth] {} link failed: {}", provider, e);
                let _ = self.event_tx.send(Event::SocialLinkFailed {
                    reason: AuthFailure::Server(e.to_string()),
                });
            }
        }
    }

    #[allow(clippy::too_many_arguments)]
    pub(super) async fn handle_finalize_onboarding(
        &mut self,
        device_id: &str,
        invite_code: Option<String>,
        crew_id: Option<String>,
        crew_name: Option<String>,
        crew_description: Option<String>,
        crew_open: Option<bool>,
        crew_avatar: Option<String>,
        display_name: &str,
        avatar_data: Option<String>,
        avatar_format: Option<String>,
        avatar_style: Option<String>,
        avatar_seed: Option<String>,
    ) {
        log::info!(
            "[onboarding] finalizing — device auth with id={}",
            device_id
        );

        let (user, _created) = match self.nakama.authenticate_device(device_id).await {
            Ok(pair) => pair,
            Err(e) => {
                log::error!("[onboarding] device auth failed: {}", e);
                let _ = self.event_tx.send(Event::OnboardingFailed {
                    reason: AuthFailure::AccountNotCreated,
                    join_error: None,
                    code: String::new(),
                });
                return;
            }
        };

        // The session is saved only when finalize succeeds (below). Saved
        // here, a failed join left a session that the next launch restored
        // into the app with no crew and no identity step. Unsaved, a retry
        // device-auths into the same account.

        if let Err(e) = self.nakama.connect_ws(self.event_tx.clone()).await {
            log::error!("[onboarding] WebSocket connect failed: {}", e);
            let _ = self.event_tx.send(Event::OnboardingFailed {
                reason: AuthFailure::NotConnected,
                join_error: None,
                code: String::new(),
            });
            return;
        }

        self.on_connected().await;

        if !display_name.is_empty() || avatar_data.is_some() {
            let avatar_url_value = if avatar_data.is_some() {
                Some(format!("/v2/storage/avatars/current/{}", user.id))
            } else {
                None
            };
            if let Err(e) = self
                .nakama
                .update_account_fields(
                    if display_name.is_empty() {
                        None
                    } else {
                        Some(display_name)
                    },
                    avatar_url_value.as_deref(),
                    None,
                )
                .await
            {
                log::warn!("[onboarding] failed to update account: {}", e);
            }
        }

        if let Some(ref data) = avatar_data {
            let fmt = avatar_format.as_deref().unwrap_or("svg");
            let mut value = serde_json::json!({
                "format": fmt,
                "data": data,
            });
            if let Some(ref style) = avatar_style {
                value["style"] = serde_json::Value::String(style.clone());
            }
            if let Some(ref seed) = avatar_seed {
                value["seed"] = serde_json::Value::String(seed.clone());
            }
            let value_str = value.to_string();
            log::info!(
                "[onboarding] writing avatar to storage ({} format, {} bytes)",
                fmt,
                value_str.len()
            );
            if let Err(e) = self
                .nakama
                .write_storage("avatars", "current", &value_str, 2, 1)
                .await
            {
                log::warn!("[onboarding] failed to write avatar: {}", e);
            }
        }

        let final_crew_id = if let Some(code) = invite_code {
            // The invite code is the authorization, so a private crew works
            // too. `join_by_invite_code` is idempotent: a retry after a later
            // step failed finds the user already a member.
            match self.nakama.join_by_invite_code(&code).await {
                Ok((id, name)) => {
                    log::info!(
                        "[onboarding] joined crew id={} name={:?} with the invite code",
                        id,
                        name
                    );
                    Some(id)
                }
                Err(e) => {
                    let error = crate::crew::InviteError::from_error(&e);
                    log::error!(
                        "[onboarding] failed to join the invited crew: {:?}: {}",
                        error,
                        e
                    );
                    let _ = self.event_tx.send(Event::OnboardingInviteFailed { error });
                    return;
                }
            }
        } else if let Some(id) = crew_id {
            if let Err(e) = self.nakama.join_group(&id).await {
                let error = crate::crew::InviteError::from_join_error(&e);
                log::error!(
                    "[onboarding] failed to join crew {}: {:?}: {}",
                    id,
                    error,
                    e
                );
                let _ = self.event_tx.send(Event::OnboardingFailed {
                    reason: AuthFailure::CrewNotJoined(error),
                    join_error: Some(error),
                    code: String::new(),
                });
                return;
            }
            Some(id)
        } else if let Some(name) = crew_name {
            match self
                .nakama
                .create_crew(
                    &name,
                    crew_description.as_deref().unwrap_or(""),
                    crew_open.unwrap_or(true),
                    crew_avatar.as_deref(),
                    &[],
                )
                .await
            {
                Ok((crew, _invite_code)) => {
                    let id = crew.id.clone();
                    let _ = self.event_tx.send(Event::CrewCreated {
                        crew,
                        invite_code: None,
                    });
                    Some(id)
                }
                Err(e) => {
                    log::error!("[onboarding] failed to create crew: {}", e);
                    let _ = self.event_tx.send(onboarding_crew_not_created(&e));
                    return;
                }
            }
        } else {
            None
        };

        if let Some(ref cid) = final_crew_id {
            self.handle_select_crew(cid).await;
        }

        if let Some(rt) = self.nakama.refresh_token() {
            let _ = session::save(rt);
        }

        let mut updated_user = user;
        updated_user.display_name = display_name.to_string();
        let _ = self
            .event_tx
            .send(Event::OnboardingReady { user: updated_user });
    }
}

/// The event of a failed crew create in finalize. It carries the server
/// token, so the client can tell `PUBLIC_CREW_WORD` from other failures.
pub(super) fn onboarding_crew_not_created(e: &crate::Error) -> Event {
    Event::OnboardingFailed {
        reason: AuthFailure::CrewNotCreated,
        join_error: None,
        code: e.server_token().unwrap_or_default(),
    }
}

/// The gRPC code of UNAVAILABLE. The account delete answers it when a crew
/// of the user cannot be handed over (spec 16 section 10.2).
const CODE_UNAVAILABLE: i64 = 14;

/// The event of a failed account delete. Only a refusal (code 14) carries the
/// server text to the UI: other server texts are not written for a user.
fn account_delete_failed(error: &crate::Error) -> Event {
    let message = (error.server_code() == Some(CODE_UNAVAILABLE))
        .then(|| error.server_message())
        .flatten()
        .filter(|m| !m.trim().is_empty());
    Event::AccountDeleteFailed {
        reason: error.to_string(),
        message,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const REFUSED: &str = "Your account was not deleted. A crew you own could not be handed to another member. Try again in a moment.";

    fn message_of(event: Event) -> Option<String> {
        match event {
            Event::AccountDeleteFailed { message, .. } => message,
            other => panic!("expected AccountDeleteFailed, got {other:?}"),
        }
    }

    #[test]
    fn a_refused_delete_carries_the_server_text() {
        let body = format!(r#"{{"code":14,"message":"{REFUSED}"}}"#);
        let event = account_delete_failed(&crate::Error::Server(body));
        assert_eq!(message_of(event).as_deref(), Some(REFUSED));
    }

    #[test]
    fn another_server_error_carries_no_text() {
        let body = r#"{"code":13,"message":"error deleting account"}"#.to_string();
        assert_eq!(
            message_of(account_delete_failed(&crate::Error::Server(body))),
            None
        );
        let html = crate::Error::Server("<html>502</html>".into());
        assert_eq!(message_of(account_delete_failed(&html)), None);
        let empty = crate::Error::Server(r#"{"code":14,"message":" "}"#.into());
        assert_eq!(message_of(account_delete_failed(&empty)), None);
    }

    #[test]
    fn a_failure_with_no_server_answer_carries_no_text() {
        let event = account_delete_failed(&crate::Error::NotConnected);
        match event {
            Event::AccountDeleteFailed { reason, message } => {
                assert_eq!(reason, "Not connected");
                assert_eq!(message, None);
            }
            other => panic!("expected AccountDeleteFailed, got {other:?}"),
        }
    }

    /// iOS decodes the event from JSON, and an old payload has no message.
    #[test]
    fn the_failed_event_round_trips_and_an_old_payload_decodes() {
        let event = Event::AccountDeleteFailed {
            reason: "Server error".into(),
            message: Some(REFUSED.into()),
        };
        let json = serde_json::to_string(&event).expect("serialize");
        let back: Event = serde_json::from_str(&json).expect("deserialize");
        assert_eq!(message_of(back).as_deref(), Some(REFUSED));

        let old = serde_json::json!({"type": "AccountDeleteFailed", "data": {"reason": "x"}});
        let old: Event = serde_json::from_value(old).expect("an old payload decodes");
        assert_eq!(message_of(old), None);
    }

    #[test]
    fn only_a_refused_refresh_token_clears_the_saved_session() {
        assert_eq!(
            saved_session_after(&crate::Error::RefreshRejected(401)),
            SavedSession::Clear
        );
        for kept in [
            crate::Error::AuthFailed("refresh failed (503 Service Unavailable)".into()),
            crate::Error::Server("Failed to get account".into()),
            crate::Error::WebSocket("connection refused".into()),
            crate::Error::NotConnected,
        ] {
            assert_eq!(saved_session_after(&kept), SavedSession::Keep, "{kept}");
        }
    }

    #[test]
    fn a_refusal_at_the_provider_reads_as_a_cancel() {
        // #87: not "Timeout waiting for authentication".
        assert_eq!(
            flow_failure_reason(SocialProvider::Discord, &OAuthError::Cancelled),
            AuthFailure::Cancelled("Discord".into())
        );
        assert_eq!(
            flow_failure_reason(SocialProvider::Steam, &OAuthError::Cancelled),
            AuthFailure::Cancelled("Steam".into())
        );
    }

    #[test]
    fn other_flow_failures_name_the_provider_and_the_cause() {
        assert_eq!(
            flow_failure_reason(SocialProvider::Twitch, &OAuthError::Timeout),
            AuthFailure::ProviderFailed {
                provider: "Twitch".into(),
                detail: "Timeout waiting for authentication".into()
            }
        );
        assert_eq!(
            flow_failure_reason(
                SocialProvider::Google,
                &OAuthError::Provider("server_error".into())
            ),
            AuthFailure::ProviderFailed {
                provider: "Google".into(),
                detail: "The provider returned an error: server_error".into()
            }
        );
    }
}
