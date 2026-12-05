//! The client holds no m3llo+.
//!
//! m3llo+ was a paid tier. It was dropped on 2026-11-30 and was never sold.
//! No user of the desktop client may see or reach anything of it, so the
//! client code holds no m3llo+ string: no message, no label, no wordmark.
//!
//! The rule, checked over the sources of the client, mello-core, the e2e
//! driver and the QA journeys: no match of `m3llo+` or `m3llo +` in any
//! case, and no string literal `"llo+"` (the wordmark drawn as separate
//! texts). This file is the one exception: it names the patterns.

use std::path::{Path, PathBuf};

/// The folders under the repository root that the rule covers.
const ROOTS: [&str; 6] = [
    "client/ui",
    "client/src",
    "client/translations",
    "mello-core/src",
    "tools/mello-driver/src",
    "qa/journeys",
];

/// The matches in `text`, as (line, the line).
fn findings(text: &str) -> Vec<(usize, String)> {
    let mut out = Vec::new();
    for (n, line) in text.lines().enumerate() {
        let lower = line.to_ascii_lowercase();
        let brand = lower.match_indices("m3llo").any(|(i, m)| {
            let rest = &lower[i + m.len()..];
            rest.starts_with('+') || rest.starts_with(" +")
        });
        if brand || line.contains("\"llo+\"") {
            out.push((n + 1, line.trim().to_string()));
        }
    }
    out
}

fn files(dir: &Path, out: &mut Vec<PathBuf>) {
    let Ok(entries) = std::fs::read_dir(dir) else {
        return;
    };
    for entry in entries.flatten() {
        let path = entry.path();
        if path.is_dir() {
            if path.file_name().is_some_and(|n| n == "node_modules") {
                continue;
            }
            files(&path, out);
        } else {
            out.push(path);
        }
    }
}

#[test]
fn the_patterns_match_what_they_should() {
    assert_eq!(findings("Keep it with M3LLO+.").len(), 1);
    assert_eq!(findings("30 days of m3llo +").len(), 1);
    assert_eq!(findings("Text { text: \"llo+\"; }").len(), 1);
    assert!(findings("m3llo.app/join/").is_empty());
    assert!(findings("THE OG CREW THAT HELPED SHAPE M3LLO").is_empty());
}

#[test]
fn the_client_holds_no_m3llo_plus() {
    let root = Path::new(env!("CARGO_MANIFEST_DIR"))
        .parent()
        .expect("the repository root");
    // This file names the patterns, so it is skipped. Built from parts, not
    // from file!(): on Windows file!() has a backslash.
    let me = Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("src")
        .join("no_plus_lint.rs");
    assert!(
        me.is_file(),
        "the lint does not find itself at {}",
        me.display()
    );
    let mut all = Vec::new();
    for dir in ROOTS {
        let before = all.len();
        files(&root.join(dir), &mut all);
        assert!(all.len() > before, "no file under {dir}");
    }
    let mut hits = Vec::new();
    for path in all {
        if path == me {
            continue;
        }
        let Ok(text) = std::fs::read_to_string(&path) else {
            continue;
        };
        for (line, found) in findings(&text) {
            let rel = path.strip_prefix(root).unwrap_or(&path);
            hits.push(format!("{}:{line}: {found}", rel.display()));
        }
    }
    assert!(
        hits.is_empty(),
        "{} m3llo+ string(s) in the client:\n{}",
        hits.len(),
        hits.join("\n")
    );
}
