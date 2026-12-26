//! Browser sign-in and link flows, run off the command loop.
//!
//! A browser flow waits for the user in the browser, for up to 120 s. The
//! command loop must not wait with it (#88): voice ticks and every other
//! command stop while the loop waits. [`BrowserFlows::start`] runs the flow on
//! a blocking thread and returns at once. The loop polls
//! [`BrowserFlows::finished`] in its `select!` and then completes the sign-in
//! or link with the result.
//!
//! The callback server has one fixed port, so one flow can wait at a time.
//! A second click on the same provider and intent opens the browser again at
//! the flow that waits; no new callback server binds (#100). A click on
//! another provider or intent stops the waiting flow and starts the new one.
//! The old listener closes on a tiny_http thread that the app cannot join, so
//! the OAuth flow retries the port while the old listener closes.

use std::sync::Arc;

use tokio::task::{JoinError, JoinHandle};

use crate::auth_discord::DiscordAuth;
use crate::auth_google::GoogleAuth;
use crate::auth_steam::SteamAuth;
use crate::auth_twitch::TwitchAuth;
use crate::config::Config;
use crate::oauth::{FlowCancel, OAuthError};

/// A provider that signs in through the browser on desktop.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum SocialProvider {
    Google,
    Discord,
    Twitch,
    Steam,
}

impl SocialProvider {
    /// The name that the user reads.
    pub fn label(self) -> &'static str {
        match self {
            Self::Google => "Google",
            Self::Discord => "Discord",
            Self::Twitch => "Twitch",
            Self::Steam => "Steam",
        }
    }

    /// The provider id for Nakama's custom authentication. Google uses its
    /// own endpoint and has none.
    pub fn custom_id(self) -> Option<&'static str> {
        match self {
            Self::Google => None,
            Self::Discord => Some("discord"),
            Self::Twitch => Some("twitch"),
            Self::Steam => Some("steam"),
        }
    }

    /// The OAuth client id, or `None` when this build has none configured.
    /// OpenID 2.0 has no client id, so Steam gives an empty value.
    pub fn client_id(self, config: &Config) -> Option<String> {
        match self {
            Self::Google => config.google_client_id.clone(),
            Self::Discord => config.discord_client_id.clone(),
            Self::Twitch => config.twitch_client_id.clone(),
            Self::Steam => Some(String::new()),
        }
    }

    /// Run the provider's browser flow. Blocking.
    pub fn run(self, client_id: &str, cancel: &FlowCancel) -> FlowResult {
        match self {
            Self::Google => GoogleAuth::authenticate(client_id, cancel)
                .map(|(code, verifier)| Credential::GoogleCode { code, verifier }),
            Self::Discord => DiscordAuth::authenticate(client_id, cancel).map(Credential::Token),
            Self::Twitch => TwitchAuth::authenticate(client_id, cancel).map(Credential::Token),
            Self::Steam => SteamAuth::authenticate(cancel).map(Credential::Token),
        }
    }
}

/// What the app does with the identity when the flow ends.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum FlowIntent {
    /// Sign in to (or create) the account of this identity.
    SignIn,
    /// Attach this identity to the current account.
    Link,
}

impl FlowIntent {
    fn describe(self) -> &'static str {
        match self {
            Self::SignIn => "sign-in",
            Self::Link => "link",
        }
    }
}

/// What a successful browser flow returns.
#[derive(Debug, PartialEq, Eq)]
pub enum Credential {
    /// Google: the authorization code and the PKCE verifier to exchange it.
    GoogleCode { code: String, verifier: String },
    /// A Discord or Twitch access token, or the Steam OpenID response.
    Token(String),
}

/// What the flow thread returns.
pub type FlowResult = Result<Credential, OAuthError>;

/// A flow that ended. `result` is `Err` when the flow thread panicked.
#[derive(Debug)]
pub struct FlowOutcome {
    pub provider: SocialProvider,
    pub intent: FlowIntent,
    pub result: Result<FlowResult, JoinError>,
}

struct Pending {
    provider: SocialProvider,
    intent: FlowIntent,
    cancel: FlowCancel,
    task: JoinHandle<FlowResult>,
}

/// What [`BrowserFlows::start`] did with a sign-in or link request.
#[derive(Debug)]
pub enum FlowStart {
    /// Started a new flow on a blocking thread.
    Started,
    /// Stopped the flow that waited and started this one.
    Replaced,
    /// Opened the browser again at the waiting flow. No new flow started.
    Reopened,
    /// The matching flow still starts. Its browser page is not open yet, so
    /// there is nothing to reopen. The flow opens the browser when it is ready.
    Starting,
    /// The browser page of the matching flow did not open again. The flow was
    /// stopped, so the caller can report the error.
    ReopenFailed(OAuthError),
}

type BrowserOpener = Arc<dyn Fn(&str) -> Result<(), OAuthError> + Send + Sync>;

/// The browser flow that waits now, if any. Owned by the command loop.
pub struct BrowserFlows {
    pending: Option<Pending>,
    open_browser: BrowserOpener,
}

impl Default for BrowserFlows {
    fn default() -> Self {
        Self {
            pending: None,
            open_browser: Arc::new(crate::oauth::open_browser),
        }
    }
}

impl BrowserFlows {
    /// Start `run` on a blocking thread and return at once. `run` gets the
    /// flow's cancel handle.
    ///
    /// With a flow waiting:
    /// - Same provider and intent: open the waiting flow's browser page again.
    ///   No new flow starts and no new callback server binds.
    /// - Another provider or intent: stop the waiting flow and start `run`.
    ///   The new flow retries the callback port while the old listener closes.
    ///
    /// Must be called inside a Tokio runtime.
    pub fn start<F>(&mut self, provider: SocialProvider, intent: FlowIntent, run: F) -> FlowStart
    where
        F: FnOnce(&FlowCancel) -> FlowResult + Send + 'static,
    {
        if let Some(waiting) = &self.pending {
            if waiting.provider == provider
                && waiting.intent == intent
                && !waiting.cancel.is_cancelled()
            {
                let Some(url) = waiting.cancel.browser_url() else {
                    log::info!(
                        "[auth] {} {} still starts; the browser page is not open yet",
                        provider.label(),
                        intent.describe(),
                    );
                    return FlowStart::Starting;
                };
                log::info!(
                    "[auth] reopening the browser for the waiting {} {}",
                    provider.label(),
                    intent.describe(),
                );
                if let Err(error) = (self.open_browser)(&url) {
                    log::warn!(
                        "[auth] could not open the browser again for the {} {}: {}",
                        provider.label(),
                        intent.describe(),
                        error
                    );
                    if let Some(waiting) = self.pending.take() {
                        waiting.cancel.cancel();
                    }
                    return FlowStart::ReopenFailed(error);
                }
                return FlowStart::Reopened;
            }
        }

        // Another provider or intent waits, or the waiting flow was stopped
        // and its outcome is not taken yet. Drop its result and start anew.
        let replaced = if let Some(waiting) = self.pending.take() {
            log::info!(
                "[auth] {} {} replaces the waiting {} {}",
                provider.label(),
                intent.describe(),
                waiting.provider.label(),
                waiting.intent.describe(),
            );
            waiting.cancel.cancel();
            true
        } else {
            false
        };

        let cancel = FlowCancel::default();
        let flow_cancel = cancel.clone();
        let task = tokio::task::spawn_blocking(move || run(&flow_cancel));
        log::info!(
            "[auth] {} {} waits for the browser, off the command loop",
            provider.label(),
            intent.describe(),
        );
        self.pending = Some(Pending {
            provider,
            intent,
            cancel,
            task,
        });
        if replaced {
            FlowStart::Replaced
        } else {
            FlowStart::Started
        }
    }

    /// Use `open` instead of the system browser, so a test can record the
    /// pages that open again.
    #[cfg(test)]
    fn with_browser<F>(open: F) -> Self
    where
        F: Fn(&str) -> Result<(), OAuthError> + Send + Sync + 'static,
    {
        Self {
            pending: None,
            open_browser: Arc::new(open),
        }
    }

    /// True while a flow waits.
    #[cfg(test)]
    pub fn is_waiting(&self) -> bool {
        self.pending.is_some()
    }

    /// Stop the waiting flow, if any. Its outcome still arrives through
    /// [`BrowserFlows::finished`], always as [`OAuthError::Aborted`]. Until
    /// then, the flow holds the port, and a new start request replaces it.
    pub fn cancel(&self) {
        if let Some(waiting) = &self.pending {
            log::info!(
                "[auth] stopping the {} {}",
                waiting.provider.label(),
                waiting.intent.describe(),
            );
            waiting.cancel.cancel();
        }
    }

    /// Wait until the waiting flow ends. With no flow, this never completes,
    /// so it is safe as a `select!` branch.
    ///
    /// Cancel safe: if the `select!` takes another branch, the flow continues
    /// and a later call returns its outcome.
    pub async fn finished(&mut self) -> FlowOutcome {
        let Some(waiting) = self.pending.as_mut() else {
            return std::future::pending().await;
        };
        let mut result = (&mut waiting.task).await;
        let Pending {
            provider,
            intent,
            cancel,
            ..
        } = self
            .pending
            .take()
            .expect("the pending flow is present until its outcome is taken");
        // The flow can end with an identity just before the cancel. The app
        // stopped it, so the identity must not be used.
        if cancel.is_cancelled() && !matches!(result, Ok(Err(OAuthError::Aborted))) {
            log::info!(
                "[auth] discarding the result of the stopped {} {}",
                provider.label(),
                intent.describe(),
            );
            result = Ok(Err(OAuthError::Aborted));
        }
        FlowOutcome {
            provider,
            intent,
            result,
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::mpsc;
    use std::time::Duration;

    const LIMIT: Duration = Duration::from_secs(10);
    const PAGE_URL: &str = "https://provider.test/authorize?state=page";

    type BrowserLog = std::sync::Arc<std::sync::Mutex<Vec<String>>>;

    /// A flow that waits until the test sends it a result, like a user who
    /// has not finished in the browser yet.
    fn gated_flow() -> (
        mpsc::Sender<FlowResult>,
        impl FnOnce(&FlowCancel) -> FlowResult + Send + 'static,
    ) {
        let (tx, rx) = mpsc::channel();
        (tx, move |_: &FlowCancel| {
            rx.recv_timeout(LIMIT).expect("the test sends a result")
        })
    }

    /// Browser flows whose opener records every URL it receives.
    fn recording_browser() -> (BrowserFlows, BrowserLog) {
        let opened = std::sync::Arc::new(std::sync::Mutex::new(Vec::<String>::new()));
        let log = std::sync::Arc::clone(&opened);
        let flows = BrowserFlows::with_browser(move |url| {
            log.lock().expect("browser log").push(url.to_string());
            Ok(())
        });
        (flows, opened)
    }

    fn opened_pages(opened: &BrowserLog) -> Vec<String> {
        opened.lock().expect("browser log").clone()
    }

    /// A flow that sets its browser page, signals that it waits, and then
    /// returns the result that the test sends.
    fn page_flow() -> (
        mpsc::Receiver<()>,
        mpsc::Sender<FlowResult>,
        impl FnOnce(&FlowCancel) -> FlowResult + Send + 'static,
    ) {
        let (ready_tx, ready_rx) = mpsc::channel();
        let (release_tx, release_rx) = mpsc::channel();
        let flow = move |cancel: &FlowCancel| {
            cancel.set_browser_url(PAGE_URL.into());
            ready_tx.send(()).expect("the test listens");
            release_rx
                .recv_timeout(LIMIT)
                .expect("the test sends a result")
        };
        (ready_rx, release_tx, flow)
    }

    /// A flow that waits until the app cancels it, like the real callback
    /// wait. It sends its cancel handle when it starts to wait.
    fn cancellable_flow() -> (
        mpsc::Receiver<FlowCancel>,
        impl FnOnce(&FlowCancel) -> FlowResult + Send + 'static,
    ) {
        let (handle_tx, handle_rx) = mpsc::channel();
        let flow = move |cancel: &FlowCancel| {
            cancel.set_browser_url(PAGE_URL.into());
            handle_tx.send(cancel.clone()).expect("the test listens");
            let deadline = std::time::Instant::now() + LIMIT;
            while !cancel.is_cancelled() && std::time::Instant::now() < deadline {
                std::thread::sleep(Duration::from_millis(2));
            }
            Err(OAuthError::Aborted)
        };
        (handle_rx, flow)
    }

    #[tokio::test]
    async fn start_returns_while_the_flow_still_waits() {
        // #88: the command handler returns while the user is in the browser,
        // so the loop can handle the next command.
        let mut flows = BrowserFlows::default();
        let (release, flow) = gated_flow();

        let started = flows.start(SocialProvider::Discord, FlowIntent::Link, flow);
        assert!(matches!(started, FlowStart::Started), "{started:?}");
        assert!(flows.is_waiting());

        // The flow has not ended: `finished` does not complete yet.
        let early = tokio::time::timeout(Duration::from_millis(50), flows.finished()).await;
        assert!(early.is_err(), "the flow ended before the browser answered");
        assert!(flows.is_waiting(), "a timed-out poll must keep the flow");

        release
            .send(Ok(Credential::Token("tok".into())))
            .expect("flow thread listens");
        let outcome = tokio::time::timeout(LIMIT, flows.finished())
            .await
            .expect("the outcome arrives");
        assert_eq!(outcome.provider, SocialProvider::Discord);
        assert_eq!(outcome.intent, FlowIntent::Link);
        assert_eq!(
            outcome.result.expect("no panic").expect("flow ok"),
            Credential::Token("tok".into())
        );
        assert!(!flows.is_waiting());
    }

    #[tokio::test]
    async fn a_second_click_on_the_same_provider_reopens_the_waiting_browser_page() {
        // #100: a closed browser tab must not leave the button dead for 120 s.
        let (mut flows, opened) = recording_browser();
        let (ready, release, first) = page_flow();
        let first = flows.start(SocialProvider::Google, FlowIntent::SignIn, first);
        assert!(matches!(first, FlowStart::Started), "{first:?}");
        ready
            .recv_timeout(LIMIT)
            .expect("the flow reached the browser wait");

        let second_ran = std::sync::Arc::new(std::sync::atomic::AtomicBool::new(false));
        let flag = std::sync::Arc::clone(&second_ran);
        let second = flows.start(SocialProvider::Google, FlowIntent::SignIn, move |_| {
            flag.store(true, std::sync::atomic::Ordering::SeqCst);
            Ok(Credential::Token("second".into()))
        });
        assert!(matches!(second, FlowStart::Reopened), "{second:?}");
        assert_eq!(
            opened_pages(&opened),
            vec![PAGE_URL.to_string()],
            "the waiting flow's page opens again"
        );
        assert!(
            !second_ran.load(std::sync::atomic::Ordering::SeqCst),
            "the second click must not start a new flow"
        );

        release
            .send(Ok(Credential::Token("first".into())))
            .expect("flow thread listens");
        let outcome = tokio::time::timeout(LIMIT, flows.finished())
            .await
            .expect("the outcome arrives");
        assert_eq!(outcome.provider, SocialProvider::Google);
        assert_eq!(outcome.intent, FlowIntent::SignIn);
        assert_eq!(
            outcome.result.expect("no panic").expect("flow ok"),
            Credential::Token("first".into())
        );
        assert!(!flows.is_waiting());
    }

    #[tokio::test]
    async fn a_same_provider_click_before_the_page_opens_keeps_the_waiting_flow() {
        // A quick double-click can arrive before the flow sets its page. The
        // first flow opens the browser once it is ready; no second flow starts.
        let (mut flows, opened) = recording_browser();
        let (started_tx, started_rx) = mpsc::channel();
        let (release_tx, release_rx) = mpsc::channel::<FlowResult>();
        let first = move |_: &FlowCancel| {
            started_tx.send(()).expect("the test listens");
            release_rx
                .recv_timeout(LIMIT)
                .expect("the test sends a result")
        };
        let first = flows.start(SocialProvider::Twitch, FlowIntent::Link, first);
        assert!(matches!(first, FlowStart::Started), "{first:?}");
        started_rx.recv_timeout(LIMIT).expect("the flow started");

        let second = flows.start(SocialProvider::Twitch, FlowIntent::Link, |_| {
            Ok(Credential::Token("second".into()))
        });
        assert!(matches!(second, FlowStart::Starting), "{second:?}");
        assert!(
            opened_pages(&opened).is_empty(),
            "no page opens before the flow sets it"
        );

        release_tx
            .send(Ok(Credential::Token("first".into())))
            .expect("flow thread listens");
        let outcome = tokio::time::timeout(LIMIT, flows.finished())
            .await
            .expect("the outcome arrives");
        assert_eq!(outcome.provider, SocialProvider::Twitch);
        assert_eq!(outcome.intent, FlowIntent::Link);
        assert_eq!(
            outcome.result.expect("no panic").expect("flow ok"),
            Credential::Token("first".into())
        );
    }

    #[tokio::test]
    async fn a_click_on_another_provider_stops_the_waiting_flow_and_starts_the_new_one() {
        let (mut flows, opened) = recording_browser();
        let (first_cancel_rx, first) = cancellable_flow();
        let first_start = flows.start(SocialProvider::Google, FlowIntent::SignIn, first);
        assert!(matches!(first_start, FlowStart::Started), "{first_start:?}");
        let first_cancel = first_cancel_rx
            .recv_timeout(LIMIT)
            .expect("the first flow waits");
        assert!(!first_cancel.is_cancelled());

        let (release_tx, release_rx) = mpsc::channel::<FlowResult>();
        let second = flows.start(SocialProvider::Discord, FlowIntent::SignIn, move |_| {
            release_rx
                .recv_timeout(LIMIT)
                .expect("the test sends the second result")
        });
        assert!(matches!(second, FlowStart::Replaced), "{second:?}");
        assert!(
            first_cancel.is_cancelled(),
            "the first flow must be stopped"
        );
        assert!(
            opened_pages(&opened).is_empty(),
            "another provider must not reopen the old browser page"
        );

        release_tx
            .send(Ok(Credential::Token("discord".into())))
            .expect("flow thread listens");
        let outcome = tokio::time::timeout(LIMIT, flows.finished())
            .await
            .expect("the new flow reports");
        assert_eq!(outcome.provider, SocialProvider::Discord);
        assert_eq!(outcome.intent, FlowIntent::SignIn);
        assert_eq!(
            outcome.result.expect("no panic").expect("flow ok"),
            Credential::Token("discord".into())
        );
        assert!(!flows.is_waiting());
    }

    #[tokio::test]
    async fn the_other_intent_for_the_same_provider_starts_a_new_flow() {
        // A sign-in flow cannot complete a link request. The new intent
        // replaces it, like another provider.
        let (mut flows, opened) = recording_browser();
        let (first_cancel_rx, first) = cancellable_flow();
        let first_start = flows.start(SocialProvider::Google, FlowIntent::SignIn, first);
        assert!(matches!(first_start, FlowStart::Started), "{first_start:?}");
        let first_cancel = first_cancel_rx
            .recv_timeout(LIMIT)
            .expect("the first flow waits");

        let second = flows.start(SocialProvider::Google, FlowIntent::Link, |_| {
            Ok(Credential::Token("linked".into()))
        });
        assert!(matches!(second, FlowStart::Replaced), "{second:?}");
        assert!(
            first_cancel.is_cancelled(),
            "the first flow must be stopped"
        );
        assert!(
            opened_pages(&opened).is_empty(),
            "a link request must not reopen the sign-in page"
        );

        let outcome = tokio::time::timeout(LIMIT, flows.finished())
            .await
            .expect("the new flow reports");
        assert_eq!(outcome.provider, SocialProvider::Google);
        assert_eq!(outcome.intent, FlowIntent::Link);
    }

    #[tokio::test]
    async fn a_failed_reopen_stops_the_waiting_flow_and_reports_the_error() {
        let mut flows =
            BrowserFlows::with_browser(|_| Err(OAuthError::Browser("no browser".into())));
        let (ready, release, first) = page_flow();
        let first = flows.start(SocialProvider::Steam, FlowIntent::SignIn, first);
        assert!(matches!(first, FlowStart::Started), "{first:?}");
        ready
            .recv_timeout(LIMIT)
            .expect("the flow reached the browser wait");

        let second = flows.start(SocialProvider::Steam, FlowIntent::SignIn, |_| {
            panic!("a failed reopen must not start a new flow")
        });
        assert!(
            matches!(
                &second,
                FlowStart::ReopenFailed(OAuthError::Browser(message)) if message == "no browser"
            ),
            "{second:?}"
        );
        assert!(!flows.is_waiting(), "the stopped flow is removed");

        // Let the stopped flow thread end; its outcome is not delivered.
        release
            .send(Err(OAuthError::Aborted))
            .expect("flow thread listens");
        let polled = tokio::time::timeout(Duration::from_millis(50), flows.finished()).await;
        assert!(polled.is_err(), "a stopped flow reports nothing");
    }

    #[tokio::test]
    async fn cancel_reaches_the_flow_and_its_outcome_still_arrives() {
        let mut flows = BrowserFlows::default();
        flows.start(SocialProvider::Steam, FlowIntent::Link, |cancel| {
            // Stands in for the callback server's wait, which `cancel` wakes.
            let deadline = std::time::Instant::now() + LIMIT;
            while !cancel.is_cancelled() && std::time::Instant::now() < deadline {
                std::thread::sleep(Duration::from_millis(5));
            }
            Err(OAuthError::Aborted)
        });

        flows.cancel();
        let outcome = tokio::time::timeout(LIMIT, flows.finished())
            .await
            .expect("the outcome arrives");
        assert!(matches!(outcome.result, Ok(Err(OAuthError::Aborted))));
        assert!(!flows.is_waiting());
    }

    #[tokio::test]
    async fn an_identity_that_arrives_before_the_cancel_is_discarded() {
        // Logout cancels the flow. A callback that arrived just before must
        // not sign in or link after the logout.
        let mut flows = BrowserFlows::default();
        let (done_tx, done_rx) = mpsc::channel();
        flows.start(SocialProvider::Twitch, FlowIntent::Link, move |_| {
            let _ = done_tx.send(());
            Ok(Credential::Token("tok".into()))
        });
        done_rx.recv_timeout(LIMIT).expect("the flow ran");

        flows.cancel();
        let outcome = tokio::time::timeout(LIMIT, flows.finished())
            .await
            .expect("the outcome arrives");
        assert!(
            matches!(outcome.result, Ok(Err(OAuthError::Aborted))),
            "{:?}",
            outcome.result
        );
    }

    #[tokio::test]
    async fn a_panicking_flow_reports_and_frees_the_slot() {
        let mut flows = BrowserFlows::default();
        flows.start(SocialProvider::Google, FlowIntent::Link, |_| {
            panic!("flow thread failed")
        });
        let outcome = tokio::time::timeout(LIMIT, flows.finished())
            .await
            .expect("the outcome arrives");
        assert!(
            outcome.result.is_err(),
            "a panic is reported as a JoinError"
        );
        assert!(!flows.is_waiting());
    }

    #[tokio::test]
    async fn finished_never_completes_without_a_flow() {
        let mut flows = BrowserFlows::default();
        let polled = tokio::time::timeout(Duration::from_millis(20), flows.finished()).await;
        assert!(polled.is_err());
    }

    #[test]
    fn steam_needs_no_client_id_and_the_others_need_theirs() {
        // Builds can set the ids at compile time: clear them for this test.
        let config = Config {
            google_client_id: None,
            discord_client_id: None,
            twitch_client_id: None,
            ..Config::default()
        };
        assert_eq!(
            SocialProvider::Steam.client_id(&config),
            Some(String::new())
        );
        for provider in [
            SocialProvider::Google,
            SocialProvider::Discord,
            SocialProvider::Twitch,
        ] {
            assert_eq!(provider.client_id(&config), None, "{provider:?}");
        }
    }
}
