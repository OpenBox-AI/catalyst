//! A message being written, and the checks it must pass before it is sent.
use super::{Mode, Row, wire::Catalog};
use crate::workspace::new_chat::has_command;
use serde::Serialize;
use serde_json::json;

const STALE: &str = "This choice changed or is unavailable. Select it again.";
pub(super) const TEXT_LIMIT: usize = 65536;

#[derive(Clone, Debug, PartialEq, Serialize)]
pub struct Attachment {
    pub name: String,
    pub mime: String,
    pub data: String,
}

/// The command or skill picked from the suggestions, and its byte span in the text.
#[derive(Clone, Debug, PartialEq)]
pub struct Selection {
    pub entry: String,
    pub revision: String,
    pub start: usize,
    pub end: usize,
}

#[derive(Clone, Debug, Default, PartialEq)]
pub struct Draft {
    pub text: String,
    pub attachments: Vec<Attachment>,
    pub selection: Option<Selection>,
    /// The developer chose to keep `@` mentions as plain text.
    pub literal_references: bool,
    /// Attachments are still being chosen or read.
    pub preparing: bool,
}

impl Draft {
    #[cfg(test)]
    pub fn new(text: impl Into<String>) -> Self {
        Self {
            text: text.into(),
            ..Self::default()
        }
    }

    pub fn is_empty(&self) -> bool {
        blank(&self.text) && self.attachments.is_empty()
    }

    pub fn unresolved_reference(&self) -> bool {
        !self.literal_references && has_reference(&self.text)
    }

    /// The draft with its text replaced. The selection survives only while the
    /// chosen command and everything on one side of it are untouched.
    pub fn edited(&self, text: &str) -> Self {
        let selection = self.selection.as_ref().and_then(|choice| {
            if text.starts_with(self.text.get(..choice.end)?) {
                return Some(choice.clone());
            }
            let tail = self.text.get(choice.start..)?;
            let start = text.strip_suffix(tail)?.len();
            Some(Selection {
                start,
                end: start + choice.end - choice.start,
                ..choice.clone()
            })
        });
        Self {
            text: text.into(),
            attachments: self.attachments.clone(),
            selection,
            literal_references: false,
            preparing: self.preparing,
        }
    }
}

/// What a valid draft sends: plain text, or a command with its arguments.
#[derive(Debug, PartialEq)]
pub(super) struct Input {
    pub text: String,
    /// The catalog entry and the catalog revision it was picked from.
    pub command: Option<(String, String)>,
}

// The whitespace JavaScript recognises, so both apps split a message alike.
fn space(c: char) -> bool {
    c == '\u{feff}' || (c.is_whitespace() && c != '\u{85}')
}

pub(super) fn blank(text: &str) -> bool {
    text.chars().all(space)
}

fn has_reference(text: &str) -> bool {
    let digits = |s: &str| !s.is_empty() && s.bytes().all(|b| b.is_ascii_digit());
    text.split(space)
        .filter_map(|word| word.strip_prefix('@'))
        .any(|word| {
            let (name, range) = match word.split_once(':') {
                Some((name, range)) => (name, Some(range)),
                None => (word, None),
            };
            !name.is_empty()
                && !name.contains('@')
                && range.is_none_or(|range| match range.split_once('-') {
                    Some((start, end)) => digits(start) && digits(end),
                    None => digits(range),
                })
        })
}

fn attachment_error(items: &[Attachment], text: &str) -> Option<&'static str> {
    if items.len() > 8 {
        return Some("Attach up to eight items at a time.");
    }
    if items
        .iter()
        .any(|i| i.name.is_empty() || i.name.len() > 256 || i.data.is_empty())
    {
        return Some("Files can’t be empty, and names must be shorter.");
    }
    let size: usize = items
        .iter()
        .map(|i| i.name.len() + i.mime.len() + i.data.len())
        .sum();
    let payload = json!({"attachments": items, "text": text}).to_string();
    if size > 88 * 1024 || payload.len() > 127 * 1024 {
        return Some("The message is too large. Remove an attachment or select a smaller area.");
    }
    (text.len() > TEXT_LIMIT).then_some("Shorten the message to 64 KiB or less.")
}

struct Token {
    start: usize,
    end: usize,
}

// The same token boundaries as the suggestions, so pasted text is checked too.
fn tokens(text: &str, provider: &str) -> Vec<Token> {
    let mut found = Vec::new();
    let mut fence = "";
    let first = text.len() - text.trim_start_matches(space).len();
    let mut offset = 0;
    for line in text.split_inclusive(['\r', '\n', '\u{2028}', '\u{2029}']) {
        let mut next = offset;
        offset += line.len();
        let trimmed = line.trim_matches(space);
        let marker = match trimmed.as_bytes().first() {
            Some(c @ (b'~' | b'`')) => &trimmed[..trimmed.bytes().take_while(|b| b == c).count()],
            _ => "",
        };
        if !fence.is_empty() {
            if marker.starts_with(fence) && marker == trimmed {
                fence = "";
            }
            continue;
        }
        if marker.len() >= 3 {
            fence = marker;
            continue;
        }
        for part in line.split_inclusive(space) {
            let start = next;
            next += part.len();
            let word = part.trim_end_matches(space);
            let candidate = match word.as_bytes().first() {
                Some(b'/') => start == first,
                Some(b'$') => provider == "codex",
                _ => false,
            };
            let head = word.split([',', ';', '!', '?', ')']).next().unwrap_or("");
            if candidate && !head.contains('\u{85}') && has_command(word, provider) {
                let end = start + head.strip_suffix('.').unwrap_or(head).len();
                found.push(Token { start, end });
            }
        }
    }
    found
}

/// Why the message can't go as written: its command or skill, or files that
/// are still being prepared. None of it depends on the chat's state.
pub fn command_problem(
    draft: &Draft,
    catalog: Option<&Catalog>,
    provider: &str,
) -> Option<&'static str> {
    submission(draft, catalog, provider).err()
}

fn submission(
    draft: &Draft,
    catalog: Option<&Catalog>,
    provider: &str,
) -> Result<Input, &'static str> {
    if draft.preparing {
        return Err("Finish reviewing attachments before sending.");
    }
    let text = &draft.text;
    let commands = tokens(text, provider);
    if !draft.attachments.is_empty() && (draft.selection.is_some() || !commands.is_empty()) {
        return Err("Send attachments separately from commands and skills.");
    }
    if commands.len() > 1 {
        return Err("Choose only one command or skill per message.");
    }
    let Some(choice) = &draft.selection else {
        if !commands.is_empty() {
            return Err("Select a command or skill from the suggestions before sending.");
        }
        return Ok(Input {
            text: text.clone(),
            command: None,
        });
    };
    let (Some(token), Some(catalog)) = (commands.first(), catalog) else {
        return Err(STALE);
    };
    let (trigger, label) = text[token.start..token.end].split_at(1);
    let mut matches = catalog
        .entries
        .iter()
        .filter(|e| e.enabled && e.trigger == trigger && e.label == label);
    if (token.start, token.end) != (choice.start, choice.end)
        || catalog.provider != provider
        || catalog.revision != choice.revision
        || matches.next().is_none_or(|e| e.id != choice.entry)
        || matches.next().is_some()
    {
        return Err(STALE);
    }
    let rest = &text[token.end..];
    let args = text[..token.start].to_owned() + rest.strip_prefix(' ').unwrap_or(rest);
    if provider == "codex" && trigger == "/" && label == "compact" && !blank(&args) {
        return Err("/compact can’t take extra text. Remove it to continue.");
    }
    Ok(Input {
        text: args,
        command: Some((choice.entry.clone(), choice.revision.clone())),
    })
}

pub(super) fn validate(row: &Row, draft: &Draft) -> Result<Input, &'static str> {
    if draft.is_empty() {
        return Err("Enter a message or attach a file.");
    }
    if draft.unresolved_reference() {
        return Err("Check the linked file before sending.");
    }
    if draft.selection.is_some() && row.mode != Mode::Execute {
        return Err("Commands and skills need Make changes mode.");
    }
    if let Some(problem) = attachment_error(&draft.attachments, &draft.text) {
        return Err(problem);
    }
    submission(draft, row.catalog.as_ref(), &row.provider)
}
