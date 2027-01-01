//! The recorded chat's deliberately small, inert text format.
use super::*;
use rune::{Span, rich};

#[derive(Debug, PartialEq)]
enum Block<'a> {
    Paragraph(&'a str),
    Heading(&'a str),
    List(bool, Vec<&'a str>),
    Table(Vec<Vec<&'a str>>),
    /// The lines of a quotation, without their marks.
    Quote(Vec<&'a str>),
    /// The lines between two fences, as they are.
    Code(Vec<&'a str>),
}

/// A line Codex writes for its own window, which means nothing outside it.
fn for_codex(line: &str) -> bool {
    let line = line.trim();
    line.trim_start_matches(':').starts_with("codex-")
        && line.starts_with(':')
        && line.contains('{')
        && line.ends_with('}')
}

fn listed(line: &str) -> Option<(bool, &str)> {
    let line = line.trim_start();
    let digits = line.trim_start_matches(|c: char| c.is_ascii_digit());
    let ordered = digits.len() != line.len();
    let rest = if ordered {
        digits.strip_prefix('.')?
    } else {
        line.strip_prefix(['-', '*'])?
    };
    rest.starts_with(char::is_whitespace)
        .then(|| (ordered, rest.trim_start()))
}

fn blocks(value: &str) -> Vec<Block<'_>> {
    let mut result = Vec::new();
    let mut pending = None;
    let mut fence = None;
    for raw in value.split('\n') {
        let line = raw.trim_end();
        let ticks = line.trim_start();
        let ticks = &ticks[..ticks.len() - ticks.trim_start_matches('`').len()];
        if let Some(open) = fence {
            // Only a bare fence at least as long as the first one ends the code.
            if ticks.len() >= open && line.trim() == ticks {
                fence = None;
                result.extend(pending.take());
            } else if let Some(Block::Code(lines)) = &mut pending {
                lines.push(raw.trim_end_matches('\r'));
            }
            continue;
        }
        if ticks.len() >= 3 && !line.trim_start()[ticks.len()..].contains('`') {
            fence = Some(ticks.len());
            result.extend(pending.replace(Block::Code(Vec::new())));
            continue;
        }
        if for_codex(line) {
            continue;
        }
        if let Some(quoted) = line.trim_start().strip_prefix('>') {
            let quoted = quoted.trim_start();
            if let Some(Block::Quote(lines)) = &mut pending {
                lines.push(quoted);
            } else {
                result.extend(pending.replace(Block::Quote(vec![quoted])));
            }
            continue;
        }
        if let Some(cells) = line.trim_start().strip_prefix('|') {
            if matches!(pending, Some(Block::List(..) | Block::Quote(_))) {
                result.extend(pending.take());
            }
            if !cells.is_empty()
                && cells
                    .chars()
                    .all(|c| c.is_whitespace() || matches!(c, ':' | '-' | '|'))
            {
                continue;
            }
            let cells = cells
                .strip_suffix('|')
                .unwrap_or(cells)
                .split('|')
                .map(str::trim)
                .collect();
            if let Some(Block::Table(rows)) = &mut pending {
                rows.push(cells);
            } else {
                pending = Some(Block::Table(vec![cells]));
            }
            continue;
        }
        if let Some((ordered, item)) = listed(line) {
            if let Some(Block::List(prev, items)) = &mut pending
                && *prev == ordered
            {
                items.push(item);
            } else {
                result.extend(pending.replace(Block::List(ordered, vec![item])));
            }
            continue;
        }
        result.extend(pending.take());
        if line.is_empty() {
            continue;
        }
        let body = line.trim_start_matches('#');
        result.push(
            if (1..=6).contains(&(line.len() - body.len())) && body.starts_with(char::is_whitespace)
            {
                Block::Heading(body.trim_start())
            } else {
                Block::Paragraph(line)
            },
        );
    }
    result.extend(pending);
    result
}

// A label is styled text only. Neither its destination nor any HTML is passed to Rune
// as a link, image, command or markup. Span offsets refer to the resulting UTF-8 text.
fn inline(value: &str, p: Palette) -> (String, Vec<Span>) {
    let mut plain = String::with_capacity(value.len());
    let mut spans = Vec::new();
    append(value, p, &mut plain, &mut spans, false);
    (plain, spans)
}

fn append(value: &str, p: Palette, plain: &mut String, spans: &mut Vec<Span>, bold: bool) {
    let mut cursor = 0;
    let mut plain_start = plain.len();
    // Repeated unmatched opening brackets share the same next closing bracket.
    let mut skip_brackets_until = 0;
    while cursor < value.len() {
        let rest = &value[cursor..];
        let ch = rest.chars().next().unwrap();
        let token = match ch {
            '*' => rest.strip_prefix("**").and_then(|s| {
                let end = s.find('*')?;
                (end > 0 && s[end..].starts_with("**")).then(|| (&s[..end], end + 4))
            }),
            '`' => rest[1..]
                .split_once('`')
                .filter(|(s, _)| !s.is_empty())
                .map(|(s, _)| (s, s.len() + 2)),
            '[' if cursor >= skip_brackets_until => {
                let close = rest.find(']').unwrap_or(rest.len());
                skip_brackets_until = cursor + close;
                rest[close..].strip_prefix("](").and_then(|s| {
                    let end = s.find(')')?;
                    (close > 1 && end > 0).then(|| (&rest[1..close], close + end + 3))
                })
            }
            _ => None,
        };
        let Some((body, len)) = token else {
            plain.push(ch);
            cursor += ch.len_utf8();
            continue;
        };
        if bold && plain_start < plain.len() {
            spans.push(Span::new(plain_start, plain.len()).bold());
        }
        if ch == '*' {
            // The inner grammar excludes asterisks, limiting nesting to one level.
            append(body, p, plain, spans, true);
        } else {
            let start = plain.len();
            plain.push_str(body);
            let span = Span::new(start, plain.len());
            let span = if bold { span.bold() } else { span };
            spans.push(if ch == '`' {
                span.mono().size(12.).bg(p.sunken, 2.)
            } else {
                span.color(p.primary).underline(p.primary)
            });
        }
        plain_start = plain.len();
        cursor += len;
    }
    if bold && plain_start < plain.len() {
        spans.push(Span::new(plain_start, plain.len()).bold());
    }
}

fn paragraph(value: &str, p: Palette, font: TextStyle) -> El {
    let (plain, spans) = inline(value, p);
    rich(plain, spans)
        .font(font)
        .color(p.foreground)
        .wrap_anywhere()
        .selectable(true)
        .min_w(0.)
        .shrink()
}

/// The most columns a table shows without scrolling sideways.
const FITS: usize = 5;

fn table(rows: Vec<Vec<&str>>, p: Palette) -> El {
    let count = rows.iter().map(Vec::len).max().unwrap_or(1);
    let mut grid = col().role("table").w_full().gap(1.).fill(p.border);
    for (index, cells) in rows.into_iter().enumerate() {
        let header = index == 0;
        let font = TextStyle::new(12., if header { 500. } else { 400. }).lh(16.);
        let mut line = row()
            .role("row")
            .w_full()
            .fill(if header { p.hover } else { p.card });
        for cell in cells {
            line = line.child(
                col()
                    .role(if header { "columnheader" } else { "cell" })
                    .w_frac(1. / count as f32)
                    .px(12.)
                    .py(8.)
                    .child(paragraph(cell, p, font)),
            );
        }
        grid = grid.child(line);
    }
    let frame = col().w_full().min_w(0.).radius(8.).border(1., p.border);
    // A scroller gives its content only the width it asks for, so a table
    // that fits is laid out without one and fills the line.
    if count <= FITS {
        frame.clip_rounded(8.).child(grid.min_w(0.))
    } else {
        frame.scroll_x().child(grid.min_w(140. * count as f32))
    }
}

pub(super) fn render(value: &str, p: Palette, k: &Kit) -> El {
    let expanded;
    let value = if let Some(prefix) = value.strip_suffix('…') {
        expanded = format!("{prefix} …");
        &expanded
    } else {
        value
    };
    let body = TextStyle::new(14., 400.).lh(22.75);
    let mut out = col().w_full().min_w(0.).gap(8.);
    for block in blocks(value) {
        out = out.child(match block {
            Block::Paragraph(s) => paragraph(s, p, body),
            Block::Heading(s) => paragraph(
                s,
                p,
                TextStyle {
                    size: 14.,
                    weight: 600.,
                    ..k.ty.ui_medium
                }
                .lh(22.75),
            ),
            Block::List(ordered, items) => {
                let mut list = col().role("list").w_full().gap(4.);
                for (i, item) in items.into_iter().enumerate() {
                    let marker = if ordered {
                        format!("{}.", i + 1)
                    } else {
                        "•".to_string()
                    };
                    list = list.child(
                        row()
                            .role("listitem")
                            .w_full()
                            .child(text(marker).font(body).color(p.foreground).min_w(20.))
                            .child(paragraph(item, p, body).grow(1.)),
                    );
                }
                list
            }
            Block::Table(rows) => table(rows, p),
            Block::Quote(lines) => col()
                .role("blockquote")
                .w_full()
                .min_w(0.)
                .gap(4.)
                .pl(12.)
                .border_sides([0., 0., 0., 2.], p.border)
                .border_layout()
                .children(
                    lines
                        .into_iter()
                        .filter(|line| !line.is_empty())
                        .map(|line| paragraph(line, p, body).color(p.muted)),
                ),
            Block::Code(lines) => col()
                .w_full()
                .min_w(0.)
                .scroll_x()
                .px(12.)
                .py(10.)
                .radius(8.)
                .border(1., p.border)
                .fill(p.sunken)
                .child(
                    text(lines.join("\n"))
                        .font(TextStyle::new(12., 400.).mono().lh(18.))
                        .color(p.foreground)
                        .selectable(true),
                ),
        });
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn prose_groups_runs_and_preserves_the_reference_grammar() {
        assert_eq!(
            blocks(
                "# Title  \n- first\n * next\n9. numbered\n0. again\n\n| A | B |\n|---|:---:|\n | one | two\n  # indented\n####### literal\n…"
            ),
            vec![
                Block::Heading("Title"),
                Block::List(false, vec!["first", "next"]),
                Block::List(true, vec!["numbered", "again"]),
                Block::Table(vec![vec!["A", "B"], vec!["one", "two"]]),
                Block::Paragraph("  # indented"),
                Block::Paragraph("####### literal"),
                Block::Paragraph("…")
            ]
        );
        assert_eq!(
            blocks("a\n\n---\n|---|\n1.no\n-\n#"),
            vec![
                Block::Paragraph("a"),
                Block::Paragraph("---"),
                Block::Paragraph("1.no"),
                Block::Paragraph("-"),
                Block::Paragraph("#")
            ]
        );
    }

    #[test]
    fn quotations_are_grouped_and_codex_marks_left_out() {
        assert_eq!(
            blocks(":codex-annotation{index=\"1\"}\nSo:\n> one\n>\n>two\n| a |\n:codexes {x}"),
            vec![
                Block::Paragraph("So:"),
                Block::Quote(vec!["one", "", "two"]),
                Block::Table(vec![vec!["a"]]),
                Block::Paragraph(":codexes {x}")
            ]
        );
        assert_eq!(
            blocks("```\n> kept\n:codex-annotation{}\n```"),
            vec![Block::Code(vec!["> kept", ":codex-annotation{}"])]
        );
    }

    #[test]
    fn a_table_that_fits_fills_the_line() {
        let mut rt = rune::Runtime::new(
            (),
            |_: &(), _| {
                let rows = vec![vec!["Check", "Result"], vec!["one", "two"]];
                let table = table(rows, Palette::new(false));
                col().child(col().w(600.).child(table.key("table")))
            },
            (800., 300.),
            rune::Env::new(false, 1.),
        );
        rt.frame(0.);
        let cells = rt.presented("table").unwrap().0;
        assert_eq!(cells[2], 600.);
    }

    #[test]
    fn code_between_fences_is_kept_as_it_is() {
        assert_eq!(
            blocks("Run:\n```sh\n# not a title\n\n  - x\n```\nDone"),
            vec![
                Block::Paragraph("Run:"),
                Block::Code(vec!["# not a title", "", "  - x"]),
                Block::Paragraph("Done")
            ]
        );
        // A longer fence holds a shorter one, and text can be cut inside one.
        assert_eq!(blocks("````\n```\na"), vec![Block::Code(vec!["```", "a"])]);
        assert_eq!(blocks("```x``` y"), vec![Block::Paragraph("```x``` y")]);
    }

    #[test]
    fn prose_uses_utf8_runs_and_never_installs_links_or_images() {
        let p = Palette::new(false);
        let (plain, spans) = inline(
            "🔥 **viết `x` [đây](file:///unused)** ![alt](https://unused) <b>literal</b>",
            p,
        );
        assert_eq!(plain, "🔥 viết x đây !alt <b>literal</b>");
        let style = |value: &str| {
            spans
                .iter()
                .find(|span| &plain[span.start as usize..span.end as usize] == value)
                .unwrap()
        };
        assert_eq!(style("x").weight, Some(600.));
        assert!(style("x").mono);
        assert_eq!(style("đây").underline, Some(p.primary));
        assert_eq!(style("đây").weight, Some(600.));
        assert_eq!(style("alt").weight, None);
        let raw = "**unfinished [literal]() `` # ~~words~~";
        assert_eq!(inline(raw, p).0, raw);
        assert_eq!(
            inline("`**literal**` [**label**](uri)", p).0,
            "**literal** **label**"
        );
    }

    #[test]
    fn prose_wraps_native_text_and_lays_out_scrollable_tables() {
        for dark in [false, true] {
            let mut rt = rune::Runtime::new(
                dark,
                |dark: &bool, _| {
                    let p = Palette::new(*dark);
                    let sample = concat!(
                        "## Heading\n- **Bold**\n- [read](topic)\n",
                        "| one | two | three |\n| --- | --- | --- |\n| a | `b` | c |\n",
                        "Longwordlongwordlongwordlongwordlongword…"
                    );
                    let prose = render(sample, p, &crate::theme::kit(*dark)).key("rendered");
                    col().child(col().w(224.).child(prose))
                },
                (320., 600.),
                rune::Env::new(dark, 1.),
            );
            rt.frame(0.);
            let [_, _, width, height] = rt.presented("rendered").unwrap().0;
            assert_eq!(width, 224.);
            assert!(height > 150.);
            assert!(rt.presented_focus_key().is_none());
        }
    }
}
