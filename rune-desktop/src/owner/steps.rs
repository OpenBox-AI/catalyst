//! The steps a command reported, each with how it ended.
use crate::{owner::label, theme::Palette};
use rune::{El, col, el, row, text};
use rune_kit::Kit;
use serde_json::Value;

pub(crate) fn list(events: &[Value], p: Palette, k: &Kit) -> El {
    let mut all = col()
        .w_full()
        .gap(8.)
        .role("list")
        .label("Progress")
        .child(el().h(1.).w_full().fill(p.border).mb(4.));
    for step in events.iter().filter(|e| e["event"] == "step") {
        let status = step["status"].as_str().unwrap_or_default();
        let disc = el().size(20., 20.).radius(10.).center();
        let mark = |words: &str, ink| text(words.to_owned()).font(k.ty.small_medium).color(ink);
        let mark = match status {
            "done" | "ok" | "applied" => disc
                .fill(p.success.bg)
                .child(rune::icon(k.glyph.check, 12.).color(p.success.fg)),
            "needs_admin" => disc.fill(p.warning.bg).child(mark("!", p.warning.fg)),
            "needs_user" => disc.fill(p.tint_brand).child(mark("i", p.tint_brand_text)),
            "skipped" | "skip" => disc.fill(p.sunken).child(mark("–", p.muted)),
            "failed" | "error" => disc.fill(p.error_surface).child(mark("×", p.danger.fg)),
            "running" | "started" => disc.child(crate::shell::spinner(14., p.primary)),
            _ => disc.border(1., p.input),
        };
        // The CLI names some steps for itself.
        let name = match step["name"].as_str().unwrap_or_default() {
            "managed_hooks" => "administrator-owned hooks",
            name => name,
        };
        let detail = step["detail"].as_str().unwrap_or_default();
        all = all.child(
            row()
                .w_full()
                .gap(8.)
                .items_center()
                .role("listitem")
                .child(mark)
                .child(label(name.to_owned(), 14., 400., p.foreground))
                .child(
                    label(detail.to_owned(), 14., 400., p.muted)
                        .grow(1.)
                        .shrink()
                        .min_w(0.)
                        .wrap_anywhere(),
                ),
        );
    }
    all
}
