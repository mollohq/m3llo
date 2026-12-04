//! Every `UserAvatar` in the UI passes the user it draws (`user-id`).
//!
//! The avatar wears the OG crown when its user shows the badge (crew quests
//! gift 5, `ui/components/og_badge.slint`). It can only ask for a user it
//! knows. An avatar with no `user-id` never wears the crown, and nothing on
//! the screen says it is missing. So every `UserAvatar { ... }` block under
//! `client/ui` binds `user-id`, or it is in [`NO_USER`] with the reason.
//!
//! The previews (`ui/previews`) draw fixtures and are not checked.

use std::path::{Path, PathBuf};

use crate::slint_source::{scan, slint_files};

/// Avatars with no user behind them: (file under `client/ui`, the component
/// that holds them, how many, why).
const NO_USER: [(&str, &str, usize, &str); 7] = [
    (
        "components/feed_quests.slint",
        "GiftTile",
        1,
        "the gift 5 tile draws a sample crown (og: true), no person",
    ),
    (
        "panels/sealed_stage.slint",
        "QuestFace",
        1,
        "the gift 5 reveal draws a sample crown (og: true), no person",
    ),
    (
        "panels/discover_panel.slint",
        "DiscoverCrewCard",
        2,
        "muted placeholders for the online count of a crew, no person",
    ),
    (
        "panels/join_crew_modal.slint",
        "JoinCrewModal",
        1,
        "the inviter of an invite code: the client has no user id for them",
    ),
    (
        "panels/invite_welcome.slint",
        "InviteWelcome",
        2,
        "the invite page: the inviter and members have no user id",
    ),
    (
        "panels/onboarding.slint",
        "DeviceUserCard",
        1,
        "onboarding, before sign-in: no user id and no badge state",
    ),
    (
        "panels/settings_modal.slint",
        "TesterTile",
        1,
        "About: the Steam avatars of the testers, not m3llo users",
    ),
];

/// The `UserAvatar` blocks in `src` that bind no `user-id`, as (line, the
/// component that holds the block).
fn findings(src: &str) -> Vec<(usize, String)> {
    let masked = scan(src).masked;
    let bytes = masked.as_bytes();
    let mut out = Vec::new();
    let mut from = 0;
    while let Some(at) = masked[from..].find("UserAvatar").map(|i| from + i) {
        from = at + "UserAvatar".len();
        let before_ok = at == 0
            || !(bytes[at - 1].is_ascii_alphanumeric() || matches!(bytes[at - 1], b'-' | b'_'));
        if !before_ok || !masked[from..].trim_start().starts_with('{') {
            continue;
        }
        let open = from + masked[from..].find('{').expect("a brace");
        let mut depth = 0usize;
        let mut close = masked.len();
        for (i, c) in masked[open..].char_indices() {
            match c {
                '{' => depth += 1,
                '}' => {
                    depth -= 1;
                    if depth == 0 {
                        close = open + i;
                        break;
                    }
                }
                _ => {}
            }
        }
        let block = &masked[open..close];
        let binds_user = block.match_indices("user-id").any(|(i, _)| {
            let prev = block[..i].chars().next_back();
            !prev.is_some_and(|p| p.is_ascii_alphanumeric() || p == '-' || p == '_')
                && block[i + "user-id".len()..].trim_start().starts_with(':')
        });
        if !binds_user {
            let line = masked[..at].matches('\n').count() + 1;
            out.push((line, holder(&masked[..at])));
        }
    }
    out
}

/// The name of the last `component X` before the end of `before`.
fn holder(before: &str) -> String {
    before
        .rmatch_indices("component ")
        .find_map(|(i, _)| {
            let name: String = before[i + "component ".len()..]
                .chars()
                .take_while(|c| c.is_ascii_alphanumeric() || *c == '-' || *c == '_')
                .collect();
            (!name.is_empty()).then_some(name)
        })
        .unwrap_or_default()
}

fn ui_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("ui")
}

#[test]
fn every_user_avatar_passes_its_user() {
    let ui = ui_root();
    let mut files = Vec::new();
    slint_files(&ui, &["previews"], &mut files);
    assert!(files.len() > 20, "found {} .slint files", files.len());
    let mut blocks = 0;
    let mut failures = Vec::new();
    let mut used = vec![0usize; NO_USER.len()];
    for file in files {
        let rel = file
            .strip_prefix(&ui)
            .unwrap_or(&file)
            .to_string_lossy()
            .replace('\\', "/");
        if rel == "components/avatar.slint" {
            continue;
        }
        let src = std::fs::read_to_string(&file).expect("read a .slint file");
        blocks += scan(&src).masked.matches("UserAvatar {").count();
        for (line, component) in findings(&src) {
            match NO_USER
                .iter()
                .position(|(f, c, _, _)| *f == rel && *c == component)
            {
                Some(i) if used[i] < NO_USER[i].2 => used[i] += 1,
                _ => failures.push(format!("client/ui/{rel}:{line} ({component})")),
            }
        }
    }
    // The scan found the avatars: the feed alone has more than this.
    assert!(blocks > 40, "{blocks} UserAvatar blocks found");
    assert!(
        failures.is_empty(),
        "a UserAvatar binds no user-id, so it never wears the OG crown of its user. \
         Pass the user id from the model, or add the block to NO_USER in \
         og_avatar_lint.rs with the reason:\n{}",
        failures.join("\n")
    );
    let stale: Vec<_> = NO_USER
        .iter()
        .zip(&used)
        .filter(|((_, _, n, _), u)| *u < n)
        .map(|((f, c, n, _), u)| format!("{f} {c}: {u} of {n}"))
        .collect();
    assert!(
        stale.is_empty(),
        "NO_USER allows more than the UI has. Lower the count or remove the line:\n{}",
        stale.join("\n")
    );
}

#[test]
fn a_block_without_user_id_is_found() {
    let src = "component Row inherits Rectangle {\n    UserAvatar {\n        size: 20px;\n        // user-id: in a comment\n        initials: \"user-id: no\";\n    }\n    UserAvatar { user-id: root.id; size: 20px; }\n}\n";
    assert_eq!(findings(src), vec![(2, "Row".to_string())]);
}
