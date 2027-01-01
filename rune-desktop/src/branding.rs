//! Sidebar assets from Catalyst's Wordmark and lucide-react 1.66.0.
//! The Lucide notices are in assets/LICENSE-Lucide.txt.
use crate::theme::Palette;
use rune::{Color, El, Icon};

static WORDMARK: Icon = Icon::svg("catalyst", include_str!("../assets/catalyst.svg"));

pub fn wordmark(dark: bool) -> El {
    wordmark_at(84., Palette::new(dark).secondary_text)
}

pub fn wordmark_at(width: f32, ink: Color) -> El {
    let height = width * 33. / 147.18;
    // Rune fits the non-square SVG in a square. Keep its transparent margins
    // outside the layout and hit-test bounds of the actual wordmark.
    rune::el()
        .size(width, height)
        .clip_rounded(0.)
        .role("image")
        .label("Catalyst")
        .child(
            rune::icon(&WORDMARK, width)
                .absolute(0., (height - width) * 0.5)
                .color(ink)
                .a11y_hidden(),
        )
}

fn glyph(label: &str) -> Option<&'static Icon> {
    macro_rules! lucide {
        ($name:literal) => {{
            static ICON: Icon =
                Icon::svg($name, include_str!(concat!("../assets/", $name, ".svg")));
            &ICON
        }};
    }
    Some(match label {
        "Back" => lucide!("chevron-left"),
        "Team" => lucide!("building-2"),
        "Overview" => lucide!("house"),
        "Decisions" => lucide!("bell"),
        "Workspace" => lucide!("list"),
        "Activity" => lucide!("activity"),
        "Costs" => lucide!("chart-no-axes-column"),
        "Rules" => lucide!("book-open"),
        "Agents" => lucide!("shield"),
        "Help" => lucide!("circle-question-mark"),
        "Settings" => lucide!("settings"),
        "Collapse sidebar" | "Expand sidebar" => lucide!("panel-left"),
        _ => return None,
    })
}

/// A Lucide icon under its own name, for icons that are not a place in the app.
pub fn lucide_icon(name: &str) -> &'static Icon {
    macro_rules! icons {
        ($($name:literal),+ $(,)?) => {
            match name {
                $($name => {
                    static ICON: Icon =
                        Icon::svg($name, include_str!(concat!("../assets/", $name, ".svg")));
                    &ICON
                })+
                _ => unreachable!("no bundled icon named {name}"),
            }
        };
    }
    icons!(
        "book-open",
        "camera",
        "check",
        "chevron-down",
        "chevron-left",
        "chevron-right",
        "cloud",
        "copy",
        "ellipsis",
        "external-link",
        "file-text",
        "folder",
        "git-branch",
        "key-round",
        "list",
        "loader-circle",
        "lock",
        "paperclip",
        "pencil",
        "scan-search",
        "search",
        "select-arrow",
        "settings",
        "shield",
        "sliders-horizontal",
        "square-terminal",
        "user",
        "x",
    )
}
pub fn lucide(name: &str, size: f32, color: Color) -> El {
    rune::icon(lucide_icon(name), size)
        .color(color)
        .a11y_hidden()
}

pub fn icon(label: &str, color: Color) -> El {
    match glyph(label) {
        Some(svg) => rune::icon(svg, 16.).color(color).a11y_hidden(),
        None => rune::el().a11y_hidden(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn sidebar_uses_the_reference_lucide_paths() {
        for (label, name) in [
            ("Overview", "house"),
            ("Decisions", "bell"),
            ("Workspace", "list"),
            ("Activity", "activity"),
            ("Costs", "chart-no-axes-column"),
            ("Rules", "book-open"),
            ("Agents", "shield"),
            ("Help", "circle-question-mark"),
            ("Settings", "settings"),
            ("Collapse sidebar", "panel-left"),
            ("Expand sidebar", "panel-left"),
        ] {
            let svg = glyph(label).unwrap();
            assert_eq!(svg.name, name);
            assert_eq!(svg.view_box(), Some([0., 0., 24., 24.]));
            assert!(svg.body.contains("stroke-width=\"1.5\""));
            assert!(svg.body.contains("stroke=\"currentColor\""));
        }
    }
    #[test]
    fn wordmark_retains_both_source_paths_and_browser_bounds() {
        let logo = include_str!("../../desktop/src/ui/logo.tsx");
        let shapes = logo
            .split_once("const CATALYST_WORDMARK = [")
            .unwrap()
            .1
            .split_once("];")
            .unwrap()
            .0;
        let paths = shapes
            .lines()
            .map(str::trim)
            .filter(|s| s.starts_with('"'))
            .collect::<Vec<_>>();
        assert_eq!(paths.len(), 2);
        for path in paths {
            assert!(WORDMARK.body.contains(path.trim_end_matches(',')));
        }
        assert_eq!(WORDMARK.view_box(), Some([0., 7., 147.18, 33.]));
        let mut rt = rune::Runtime::new(
            (),
            |_, _| rune::col().child(wordmark(false).key("logo")),
            (240., 140.),
            rune::Env::new(false, 1.),
        );
        rt.frame(0.);
        let rect = rt.presented("logo").unwrap().0;
        assert_eq!(rect[2], 84.);
        assert!((rect[3] - 18.828125).abs() < 0.01);
    }
}
