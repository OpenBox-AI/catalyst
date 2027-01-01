//! ToolLogo's two tile sizes from desktop/src/ui/agent-marks.tsx. Claude and OpenAI
//! use OpenBox's public docs paths. Meta is simple-icons 13.21.0 icons/meta.svg.

use rune::{Color, El, Family, Icon, TextStyle, color::hex, el, icon, text};

const TILE: f32 = 36.;
const MARK: f32 = 20.;
const RADIUS: f32 = 8.;
const SMALL_TILE: f32 = 28.;
const SMALL_MARK: f32 = 16.;
const SMALL_RADIUS: f32 = 6.;

fn glyph(provider: &str) -> Option<&'static Icon> {
    static CLAUDE: Icon = Icon::svg(
        "claude-code",
        include_str!("../assets/marks/claude-code.svg"),
    );
    static OPENAI: Icon = Icon::svg("codex", include_str!("../assets/marks/codex.svg"));
    static META: Icon = Icon::svg("muse", include_str!("../assets/marks/muse.svg"));
    match provider {
        "claude-code" => Some(&CLAUDE),
        "codex" => Some(&OPENAI),
        "muse" => Some(&META),
        _ => None,
    }
}

fn colors(provider: &str, dark: bool) -> (Color, Color) {
    let (tile, ink) = match (provider, dark) {
        ("claude-code", _) => (if dark { "#262624" } else { "#faf9f5" }, "#d97757"),
        ("codex", false) => ("#ffffff", "#000000"),
        ("codex", true) => ("#000000", "#ffffff"),
        ("muse", false) => ("#ffffff", "#0467df"),
        ("muse", true) => ("#000000", "#4c8dff"),
        _ => ("#375582", "#ffffff"),
    };
    (hex(tile).unwrap(), hex(ink).unwrap())
}

pub fn mark(provider: &str, dark: bool) -> El {
    tile(provider, dark, TILE, MARK, RADIUS)
}

pub fn small(provider: &str, dark: bool) -> El {
    tile(provider, dark, SMALL_TILE, SMALL_MARK, SMALL_RADIUS)
}

fn tile(provider: &str, dark: bool, side: f32, glyph_size: f32, radius: f32) -> El {
    let (tile, ink) = colors(provider, dark);
    let content = match glyph(provider) {
        Some(svg) => icon(svg, glyph_size),
        None => text(provider.chars().take(2).collect::<String>().to_uppercase())
            .font(TextStyle::new(12., 700.).family(Family::Mono)),
    };
    el().size(side, side)
        .center()
        .radius(radius)
        .fill(tile)
        .border(1., hex("#ffffff1f").unwrap())
        .a11y_hidden()
        .child(content.color(ink).a11y_hidden())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn bundled_paths_are_the_even_odd_tool_logo_marks() {
        let source = include_str!("../../desktop/src/ui/agent-marks.tsx");
        for (provider, symbol) in [
            ("claude-code", "CLAUDE"),
            ("codex", "OPENAI"),
            ("muse", "META"),
        ] {
            let start = format!("const {symbol} = \"");
            let path = source
                .split_once(&start)
                .unwrap()
                .1
                .split_once('"')
                .unwrap()
                .0;
            let icon = glyph(provider).unwrap();
            assert_eq!(icon.view_box(), Some([0., 0., 24., 24.]));
            assert!(icon.body.contains(&format!("d=\"{path}\"")));
            assert!(icon.body.contains("fill-rule=\"evenodd\""));
            assert!(icon.body.contains("fill=\"currentColor\""));
        }
        assert!(glyph("other").is_none());
    }

    #[test]
    fn regular_tiles_match_browser_theme_tokens() {
        assert_eq!((SMALL_TILE, SMALL_MARK, SMALL_RADIUS), (28., 16., 6.));
        assert_eq!((TILE, MARK, RADIUS), (36., 20., 8.));
        for (provider, light, dark) in [
            (
                "claude-code",
                ("#faf9f5", "#d97757"),
                ("#262624", "#d97757"),
            ),
            ("codex", ("#ffffff", "#000000"), ("#000000", "#ffffff")),
            ("muse", ("#ffffff", "#0467df"), ("#000000", "#4c8dff")),
            ("other", ("#375582", "#ffffff"), ("#375582", "#ffffff")),
        ] {
            for (mode, (bg, fg)) in [(false, light), (true, dark)] {
                let (tile, ink) = colors(provider, mode);
                assert_eq!(tile.hex(), format!("{bg}ff"));
                assert_eq!(ink.hex(), format!("{fg}ff"));
            }
        }
    }
}
