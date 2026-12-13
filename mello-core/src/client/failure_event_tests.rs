//! The failure events of crew create and update, profile save and voice
//! channel changes. Each carries the server token in `code`, so a client
//! can tell `PUBLIC_CREW_WORD` from other failures without the error text.

use super::moderation_tests::{client, events_of, nakama};
use crate::command::Command;
use crate::events::{AuthFailure, Event, VoiceChannelAction};

fn word_refused(name: &str) -> Option<&'static str> {
    match name {
        "create_crew" | "update_crew" => Some("!PUBLIC_CREW_WORD"),
        _ => None,
    }
}

#[tokio::test(flavor = "current_thread")]
async fn a_refused_crew_create_carries_the_word_code() {
    let (config, _seen) = nakama(word_refused).await;
    let (mut client, events) = client(config);
    client
        .handle_command(Command::CreateCrew {
            name: "Brawl Bros".into(),
            description: String::new(),
            open: true,
            avatar: None,
            invite_user_ids: vec![],
        })
        .await;
    match events_of(&events).as_slice() {
        [Event::CrewCreateFailed { code, reason }] => {
            assert_eq!(code, "PUBLIC_CREW_WORD");
            assert!(reason.contains("PUBLIC_CREW_WORD"), "{reason}");
        }
        other => panic!("expected CrewCreateFailed, got {other:?}"),
    }
}

#[tokio::test(flavor = "current_thread")]
async fn a_refused_crew_update_carries_the_word_code() {
    let (config, _seen) = nakama(word_refused).await;
    let (mut client, events) = client(config);
    client
        .handle_command(Command::UpdateCrew {
            crew_id: "crew-1".into(),
            name: Some("Brawl Bros".into()),
            description: None,
            avatar: None,
            open: None,
            invite_policy: None,
        })
        .await;
    match events_of(&events).as_slice() {
        [Event::CrewUpdateFailed { code, .. }] => assert_eq!(code, "PUBLIC_CREW_WORD"),
        other => panic!("expected CrewUpdateFailed, got {other:?}"),
    }
}

/// The crew create in onboarding carries the code too. A failure with no
/// code keeps the JSON of before: the field is left out.
#[test]
fn a_refused_onboarding_crew_carries_the_word_code() {
    let e = crate::Error::Server(r#"{"code":3,"message":"PUBLIC_CREW_WORD"}"#.into());
    match super::auth::onboarding_crew_not_created(&e) {
        Event::OnboardingFailed {
            reason: AuthFailure::CrewNotCreated,
            join_error: None,
            code,
        } => assert_eq!(code, "PUBLIC_CREW_WORD"),
        other => panic!("expected OnboardingFailed, got {other:?}"),
    }
    let old = serde_json::to_value(super::auth::onboarding_crew_not_created(
        &crate::Error::Internal("no answer".into()),
    ))
    .expect("the event serializes");
    assert_eq!(old["type"], "OnboardingFailed");
    assert!(old["data"].get("code").is_none(), "{old}");
}

fn profile_save() -> Command {
    Command::UpdateProfile {
        display_name: "Max".into(),
        avatar_data: Some("PHN2Zy8+".into()),
        avatar_format: Some("svg".into()),
        avatar_style: None,
        avatar_seed: None,
    }
}

/// A refused account update sends `ProfileUpdateFailed`. Before, the
/// failure went only to the log and the app waited.
#[tokio::test(flavor = "current_thread")]
async fn a_refused_profile_save_sends_the_failure() {
    let (config, seen) = nakama(|name| match name {
        "/v2/account" => Some("!NAME_NOT_ALLOWED"),
        _ => Some("{}"),
    })
    .await;
    let (mut client, events) = client(config);
    client.handle_command(profile_save()).await;
    match events_of(&events).as_slice() {
        [Event::ProfileUpdateFailed { code, .. }] => assert_eq!(code, "NAME_NOT_ALLOWED"),
        other => panic!("expected ProfileUpdateFailed, got {other:?}"),
    }
    let names: Vec<String> = seen
        .lock()
        .expect("lock")
        .iter()
        .map(|(n, _)| n.clone())
        .collect();
    assert_eq!(names, ["/v2/storage", "/v2/account"]);
}

/// A failed avatar write stops the save before the account update. A
/// storage write failure has no server token.
#[tokio::test(flavor = "current_thread")]
async fn a_failed_avatar_write_sends_the_failure() {
    let (config, seen) = nakama(|_| None).await;
    let (mut client, events) = client(config);
    client.handle_command(profile_save()).await;
    match events_of(&events).as_slice() {
        [Event::ProfileUpdateFailed { code, reason }] => {
            assert_eq!(code, "");
            assert!(reason.contains("storage write failed"), "{reason}");
        }
        other => panic!("expected ProfileUpdateFailed, got {other:?}"),
    }
    let names: Vec<String> = seen
        .lock()
        .expect("lock")
        .iter()
        .map(|(n, _)| n.clone())
        .collect();
    assert_eq!(
        names,
        ["/v2/storage"],
        "no account update after a failed write"
    );
}

/// Channel create, rename and delete failures are `VoiceChannelFailed`
/// with the action, not the generic `Error`.
#[tokio::test(flavor = "current_thread")]
async fn a_refused_channel_change_sends_the_channel_failure() {
    let (config, _seen) = nakama(|_| Some("!ADMIN_ONLY")).await;
    let (mut client, events) = client(config);
    let cases = [
        (
            Command::CreateVoiceChannel {
                crew_id: "crew-1".into(),
                name: "Ranked".into(),
            },
            VoiceChannelAction::Create,
            "",
        ),
        (
            Command::RenameVoiceChannel {
                crew_id: "crew-1".into(),
                channel_id: "ch-2".into(),
                name: "Ranked".into(),
            },
            VoiceChannelAction::Rename,
            "ch-2",
        ),
        (
            Command::DeleteVoiceChannel {
                crew_id: "crew-1".into(),
                channel_id: "ch-2".into(),
            },
            VoiceChannelAction::Delete,
            "ch-2",
        ),
    ];
    for (command, want_action, want_channel) in cases {
        client.handle_command(command).await;
        match events_of(&events).as_slice() {
            [Event::VoiceChannelFailed {
                crew_id,
                channel_id,
                action,
                code,
                ..
            }] => {
                assert_eq!(crew_id, "crew-1");
                assert_eq!(channel_id, want_channel);
                assert_eq!(*action, want_action);
                assert_eq!(code, "ADMIN_ONLY");
            }
            other => panic!("expected VoiceChannelFailed for {want_action:?}, got {other:?}"),
        }
    }
}
