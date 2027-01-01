//! An agent's own words: prose, code that can be copied, and the project files
//! it linked. A link's label is untrusted, so its real path is what is shown,
//! and the host checks that path again before anything is read.
use super::*;
use rune::Span;

#[derive(Debug, PartialEq)]
enum Part<'a> {
    Prose(&'a str),
    Code(&'a str, &'a str),
}

/// Three or more of one mark, up to three spaces in, and what follows them.
fn fence(line: &str) -> Option<(&str, &str)> {
    let line = line.trim_end_matches(['\n', '\r']);
    let inner = line.trim_start_matches(' ');
    if line.len() - inner.len() > 3 {
        return None;
    }
    let mark = inner.chars().next().filter(|c| matches!(c, '`' | '~'))?;
    let len = inner.len() - inner.trim_start_matches(mark).len();
    (len >= 3).then(|| (&inner[..len], inner[len..].trim()))
}

fn parts(value: &str) -> Vec<Part<'_>> {
    let mut parts = Vec::new();
    let mut open: Option<(&str, &str)> = None;
    let mut start = 0;
    let mut offset = 0;
    for line in value.split_inclusive('\n') {
        let at = offset;
        offset += line.len();
        let Some((mark, info)) = fence(line) else {
            continue;
        };
        match open {
            None => {
                parts.push(Part::Prose(&value[start..at]));
                let plain = |c: char| c.is_ascii_alphanumeric() || "_.+#-".contains(c);
                let named = !info.is_empty() && info.len() <= 32 && info.chars().all(plain);
                open = Some((mark, if named { info } else { "" }));
            }
            Some((first, language)) => {
                if !info.is_empty() || !mark.starts_with(first) {
                    continue;
                }
                parts.push(Part::Code(&value[start..at], language));
                open = None;
            }
        }
        start = offset;
    }
    parts.push(match open {
        Some((_, language)) => Part::Code(&value[start..], language),
        None => Part::Prose(&value[start..]),
    });
    parts.retain(|part| !matches!(part, Part::Prose(words) if words.trim().is_empty()));
    parts
}

/// Project files named by links, never more than a screenful.
fn files(value: &str) -> Vec<&str> {
    let mut found: Vec<&str> = Vec::new();
    for line in value.split('\n').filter(|line| !line.contains('`')) {
        let mut from = 0;
        while let Some(middle) = line[from..].find("](").map(|i| from + i) {
            let rest = middle + 2;
            from = rest;
            let Some(open) = line[..middle].rfind(['[', ']']) else {
                continue;
            };
            let words = &line[open + 1..middle];
            let Some(end) = line[rest..].find(['(', ')']).map(|i| rest + i) else {
                continue;
            };
            let path = &line[rest..end];
            if line.as_bytes()[open] != b'['
                || line[..open].ends_with('!')
                || !(1..=256).contains(&words.chars().count())
                || !line[end..].starts_with(')')
                || !(1..=1024).contains(&path.chars().count())
            {
                continue;
            }
            let path = path.strip_prefix("./").unwrap_or(path);
            let good = path.split('/').all(|part| {
                let first = part.chars().next();
                first.is_some_and(|c| c.is_alphanumeric() || matches!(c, '_' | '-'))
                    && part
                        .chars()
                        .all(|c| c.is_alphanumeric() || matches!(c, '_' | ' ' | '.' | '-'))
                    && !part.ends_with(['.', ' '])
            });
            if good && !found.contains(&path) {
                found.push(path);
                if found.len() == 32 {
                    return found;
                }
            }
        }
    }
    found
}

const WORDS: &str = " async await break case class const continue def else export false fn for from func function if import in let match new null pub return struct true type use var while ";

/// Comments, quoted text, numbers and common words stand out. Long code stays
/// plain so it can be drawn while it still arrives.
fn highlight(code: &str, p: Palette) -> Vec<Span> {
    let mut spans = Vec::new();
    if code.len() > 32_768 {
        return spans;
    }
    let bytes = code.as_bytes();
    let word = |b: u8| b.is_ascii_alphanumeric() || b == b'_';
    let mut i = 0;
    while i < bytes.len() {
        let line = || code[i..].find('\n').map_or(code.len(), |n| i + n);
        match bytes[i] {
            b'#' => {
                let end = line();
                spans.push(Span::new(i, end).italic().color(p.muted));
                i = end;
            }
            b'/' if bytes.get(i + 1) == Some(&b'/') => {
                let end = line();
                spans.push(Span::new(i, end).italic().color(p.muted));
                i = end;
            }
            quote @ (b'"' | b'\'') => {
                let mut end = i + 1;
                while end < bytes.len() && bytes[end] != quote && bytes[end] != b'\n' {
                    end += if bytes[end] == b'\\' { 2 } else { 1 };
                }
                if bytes.get(end) == Some(&quote) {
                    spans.push(Span::new(i, end + 1).color(p.primary));
                    i = end + 1;
                } else {
                    i += 1;
                }
            }
            b if word(b) => {
                let end = i + bytes[i..].iter().take_while(|b| word(**b)).count();
                let name = &code[i..end];
                if name.bytes().all(|b| b.is_ascii_digit()) || WORDS.contains(&format!(" {name} "))
                {
                    spans.push(Span::new(i, end).weight(600.).color(p.foreground));
                }
                i = end;
            }
            _ => i += 1,
        }
    }
    spans
}

fn code(chat: &Chat, value: &str, language: &str, key: &str, p: Palette, k: &Kit) -> El {
    let said = chat.connected.copied.as_ref().filter(|(c, _)| c == value);
    let said = said.map(|(_, ok)| {
        if *ok {
            "Copied"
        } else {
            "Copy failed. Select the code to copy it."
        }
    });
    let small = |words: &str| {
        text(words.to_owned())
            .font(TextStyle::new(12., 400.).lh(18.))
            .color(p.muted)
    };
    let name = if language.is_empty() {
        "Code"
    } else {
        language
    };
    let words = value.to_owned();
    col()
        .w_full()
        .radius(8.)
        .border(1., p.border)
        .fill(p.sunken.alpha(p.sunken.a * 0.4))
        .child(
            row()
                .w_full()
                .items_center()
                .gap(8.)
                .px(12.)
                .py(4.)
                .child(
                    small(name)
                        .font(TextStyle::new(12., 400.).mono().lh(18.))
                        .grow(1.),
                )
                .children(said.map(|words| small(words).role("status")))
                .child(
                    Button::new("Copy code")
                        .icon(crate::branding::lucide_icon("copy"))
                        .variant(ButtonVariant::Ghost)
                        .control_size(ControlSize::Small)
                        .disabled(value.is_empty())
                        .on_press_tx(move |_: &mut Desktop, tx| {
                            let copied = words.clone();
                            tx.copy_then(words.clone(), move |s: &mut Desktop, result, _| {
                                if let Some(chat) = current_mut(s) {
                                    chat.connected.copied = Some((copied, result.is_ok()));
                                }
                            });
                        })
                        .build(k)
                        .key(format!("{key}-copy"))
                        .press_on_return(),
                ),
        )
        .child(el().w_full().h(1.).fill(p.border))
        .child(
            col()
                .key(key.to_owned())
                .label(if language.is_empty() {
                    "Code".into()
                } else {
                    format!("{language} code")
                })
                .w_full()
                .max_h(384.)
                .padding(12.)
                .focusable(true)
                .scroll(ScrollSpec {
                    stick_bottom: false,
                })
                .child(
                    rune::rich(
                        value.trim_end_matches('\n').to_owned(),
                        highlight(value.trim_end_matches('\n'), p),
                    )
                    .font(TextStyle::new(12., 400.).mono().lh(19.5))
                    .color(p.foreground)
                    .wrap_anywhere()
                    .selectable(true),
                ),
        )
}

pub(super) fn view(chat: &Chat, value: &str, index: usize, p: Palette, k: &Kit) -> El {
    let mut out = col().w_full().min_w(0.).gap(12.);
    for (n, part) in parts(value).into_iter().enumerate() {
        let words = match part {
            Part::Code(value, language) => {
                out = out.child(code(
                    chat,
                    value,
                    language,
                    &format!("turn-code-{index}-{n}"),
                    p,
                    k,
                ));
                continue;
            }
            Part::Prose(words) => words,
        };
        // One endless line would be slow to read as formatted text.
        if words.len() > 65_536 || words.split('\n').any(|line| line.len() > 4096) {
            out = out.child(
                text(words.to_owned())
                    .font(TextStyle::new(14., 400.).lh(22.75))
                    .color(p.foreground)
                    .wrap_anywhere()
                    .selectable(true),
            );
            continue;
        }
        let mut block = col()
            .w_full()
            .min_w(0.)
            .gap(8.)
            .child(prose::render(words, p, k));
        let files = files(words);
        if !files.is_empty() && chat.run.live().is_some() {
            let mut list = row().w_full().flex_wrap().gap(4.);
            for path in files {
                let open = path.to_owned();
                list = list.child(
                    Button::new(path)
                        .icon(crate::branding::lucide_icon("file-text"))
                        .variant(ButtonVariant::Outline)
                        .control_size(ControlSize::Small)
                        .on_press(move |s: &mut Desktop| connected::preview_file(s, &open))
                        .build(k)
                        .label(format!("Preview {path}"))
                        .key(format!("turn-file-{index}-{n}-{path}"))
                        .press_on_return(),
                );
            }
            block = block.child(list);
        }
        out = out.child(block);
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn code_ends_only_at_its_own_fence() {
        assert_eq!(
            parts("Read:\n```rust\nlet a = \"~~~\";\n~~~\n``` more\n```\nDone\n"),
            [
                Part::Prose("Read:\n"),
                Part::Code("let a = \"~~~\";\n~~~\n``` more\n", "rust"),
                Part::Prose("Done\n"),
            ]
        );
        // Still arriving, and an odd language name.
        assert_eq!(parts("````a b\nx\n```"), [Part::Code("x\n```", "")]);
        assert_eq!(parts("  \n"), []);
    }

    #[test]
    fn only_files_inside_the_project_can_be_previewed() {
        assert_eq!(
            files("See [main](./src/main.rs), [main](src/main.rs) and [it](docs/a b.md)."),
            ["src/main.rs", "docs/a b.md"]
        );
        for text in [
            "![image](a.png)",
            "[up](../secret)",
            "[root](/etc/passwd)",
            "[web](https://example.com)",
            "[hidden](.env)",
            "`[code](a.rs)`",
            "[](a.rs)",
            "[dot](a.)",
        ] {
            assert!(files(text).is_empty(), "{text}");
        }
    }

    #[test]
    fn highlighting_covers_whole_tokens_and_never_splits_a_character() {
        let p = Palette::new(false);
        let code = "let café = \"é\\\"\"; // don’t 12\n#x\n'open\nreturned 42";
        let marked: Vec<&str> = highlight(code, p)
            .iter()
            .map(|span| &code[span.start as usize..span.end as usize])
            .collect();
        assert_eq!(marked, ["let", "\"é\\\"\"", "// don’t 12", "#x", "42"]);
        assert!(highlight(&"let ".repeat(10_000), p).is_empty());
    }
}
