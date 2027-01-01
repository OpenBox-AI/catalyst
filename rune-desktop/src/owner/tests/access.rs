//! What a keyboard and a screen reader get on every page.
use super::*;
use crate::{Section, theme::Palette};
use rune::Color;

/// Every page, with the desktop app's own sample data. Lists each control that
/// has no name or that the keyboard cannot reach.
#[test]
#[ignore = "reads the recorded pages named by RUNE_SAMPLE_PAGES"]
fn every_control_has_a_name_and_takes_the_keyboard() {
    let mut w = pictures::pages();
    let mut faults = Vec::new();
    let mut count = 0;
    let mut look = |w: &mut Window, page: String| {
        for _ in 0..3 {
            w.after(1.);
        }
        let tree = w.rt.accessibility_json();
        let mut unnamed = Vec::new();
        controls(&tree, &mut unnamed, &mut count);
        faults.extend(unnamed.into_iter().map(|what| format!("{page}: {what}")));
        for e in w.rt.elements().iter().filter(|e| !e.exiting && !e.inert) {
            let control = matches!(e.role, "button" | "switch" | "checkbox" | "link" | "tab");
            if control && !e.focusable && e.opacity > 0.9 {
                let name = e.label.clone().or(e.key.clone()).unwrap_or_default();
                faults.push(format!("{page}: no keyboard for {} {name}", e.role));
            }
        }
    };
    for section in crate::navigation::ALL {
        w.rt.update(|s, _| s.go(section));
        look(&mut w, format!("{section:?}"));
    }
    for tab in [
        "",
        "claude-code",
        "codex",
        "safety",
        "privacy",
        "resources",
        "storage",
        "vault",
    ] {
        w.rt.update(|s, _| {
            s.go(Section::Settings);
            s.settings_tab = tab.into();
            s.filters.provider = (tab.contains("cod")).then(|| tab.into());
            s.refresh()
        });
        look(&mut w, format!("Settings {tab}"));
    }
    assert!(count > 100, "only {count} controls were seen");
    faults.sort();
    faults.dedup();
    assert!(faults.is_empty(), "{count} controls\n{}", faults.join("\n"));
}

fn controls(node: &Value, unnamed: &mut Vec<String>, count: &mut usize) {
    match node {
        Value::Array(all) => all.iter().for_each(|v| controls(v, unnamed, count)),
        Value::Object(map) => {
            let role = map.get("role").and_then(Value::as_str).unwrap_or_default();
            let known = [
                "button",
                "switch",
                "checkbox",
                "link",
                "tab",
                "textinput",
                "combobox",
            ];
            if known.contains(&role.to_lowercase().replace(['_', '-'], "").as_str()) {
                *count += 1;
                let named = ["label", "name"].iter().any(|key| {
                    map.get(*key)
                        .and_then(Value::as_str)
                        .is_some_and(|v| !v.trim().is_empty())
                });
                if !named {
                    let mut short = map.clone();
                    short.remove("children");
                    unnamed.push(format!("no name: {}", Value::Object(short)));
                }
            }
            map.values().for_each(|v| controls(v, unnamed, count));
        }
        _ => {}
    }
}

fn light(c: Color) -> f64 {
    let part = |v: f32| {
        let v = f64::from(v);
        if v <= 0.04045 {
            v / 12.92
        } else {
            ((v + 0.055) / 1.055).powf(2.4)
        }
    };
    0.2126 * part(c.r) + 0.7152 * part(c.g) + 0.0722 * part(c.b)
}
fn over(top: Color, under: Color) -> Color {
    let mix = |a: f32, b: f32| a * top.a + b * (1. - top.a);
    Color {
        r: mix(top.r, under.r),
        g: mix(top.g, under.g),
        b: mix(top.b, under.b),
        a: 1.,
    }
}
fn contrast(ink: Color, ground: Color) -> f64 {
    let (a, b) = (light(over(ink, ground)), light(ground));
    (a.max(b) + 0.05) / (a.min(b) + 0.05)
}
#[test]
fn words_stand_out_from_what_they_are_drawn_on() {
    for dark in [false, true] {
        let p = Palette::new(dark);
        let on = |tint: Color| over(tint, p.card);
        for (name, ink, ground) in [
            ("text", p.foreground, p.background),
            ("muted text", p.muted, p.background),
            ("muted text on a card", p.muted, p.card),
            ("muted text in an inset box", p.muted, on(p.sunken)),
            ("secondary text", p.secondary_text, p.card),
            ("a link", p.primary, p.card),
            ("the main button", p.primary_text, p.primary),
            ("a tab", p.tab_text, p.background),
            ("a warning", p.secondary_text, on(p.warning_surface)),
            ("an error", p.error_ink, on(p.error_surface)),
        ] {
            let found = contrast(ink, ground);
            assert!(found >= 4.5, "{name}, dark {dark}: {found:.2}");
        }
        for ground in [p.background, p.card] {
            let found = contrast(p.ring, ground);
            assert!(found >= 3., "the focus ring, dark {dark}: {found:.2}");
        }
    }
}

/// Words of a control that do not fit in it, on every page of the sample
/// data, in both themes and at the narrowest and a usual width.
#[test]
#[ignore = "reads the recorded pages named by RUNE_SAMPLE_PAGES"]
fn no_control_cuts_its_words_off() {
    let mut cut = std::collections::BTreeSet::new();
    for dark in [false, true] {
        for width in [960., 1280.] {
            let mut w = pictures::pages_at((width, 860.), dark);
            let mut look = |w: &mut Window, page: String| {
                for _ in 0..3 {
                    w.after(1.);
                }
                for (words, name) in crate::theme::cut_words(&w.rt) {
                    // A row shortens the name of a chat or project in it, and
                    // the sidebar this one title, as the desktop app does.
                    if (name.contains(&words) || words == "System")
                        && !name.starts_with("View ")
                        && !name.contains(" · ")
                        && name != "Upgrade to the Team plan"
                    {
                        cut.insert(format!("{page}: {words} in {name}"));
                    }
                }
            };
            for section in crate::navigation::ALL {
                w.rt.update(|s, _| s.go(section));
                look(&mut w, format!("{section:?}"));
            }
            for tab in [
                "",
                "claude-code",
                "codex",
                "muse",
                "safety",
                "privacy",
                "relay",
            ] {
                w.rt.update(|s, _| {
                    s.go(Section::Settings);
                    s.settings_tab = tab.into();
                });
                look(&mut w, format!("Settings {tab}"));
            }
        }
    }
    for line in &cut {
        println!("CUT {line}");
    }
    assert!(cut.is_empty(), "{} cut", cut.len());
}
