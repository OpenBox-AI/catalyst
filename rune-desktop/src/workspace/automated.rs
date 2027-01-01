//! Prompts an app or an agent wrote instead of the developer. They wrap what
//! they say in tags, which a reader of the conversation does not need first.

/// The tags such prompts start with. Anything else is shown as it was sent:
/// a developer may paste markup of their own.
const WRAPPERS: [&str; 7] = [
    "wake",
    "relay",
    "coordinator-relay",
    "project_claude_message",
    "task-notification",
    "ci-monitor-event",
    "side-sessions-event",
];
/// Where the words are, the best place first.
const WORDS: [&str; 4] = ["message", "cited", "note", "summary"];

/// The text between the first pair of these tags.
fn inside<'a>(value: &'a str, tag: &str) -> Option<&'a str> {
    let mut rest = value;
    loop {
        let from = rest.find(&format!("<{tag}"))?;
        rest = &rest[from + 1 + tag.len()..];
        if rest.starts_with(['>', ' ', '\n']) {
            let (_, body) = rest.split_once('>')?;
            let end = body.find(&format!("</{tag}>"))?;
            return Some(body[..end].trim()).filter(|body| !body.is_empty());
        }
    }
}

fn plain(value: &str) -> String {
    value
        .replace("&lt;", "<")
        .replace("&gt;", ">")
        .replace("&quot;", "\"")
        .replace("&amp;", "&")
}

/// What a wrapped prompt says, or nothing when its words were cut off.
/// `None` is a prompt that is not wrapped.
pub(super) fn read(prompt: &str) -> Option<Option<String>> {
    let name = prompt.trim_start().strip_prefix('<')?;
    let end = name.find(|c: char| !(c.is_ascii_alphanumeric() || matches!(c, '-' | '_')))?;
    WRAPPERS.contains(&&name[..end]).then(|| {
        let words = WORDS.iter().find_map(|tag| inside(prompt, tag));
        words.map(plain)
    })
}

#[cfg(test)]
mod tests {
    use super::read;

    #[test]
    fn the_words_are_taken_out_of_their_wrapper() {
        let wake = "<wake reason=\"mention\"> <project id=\"p\"> <message from=\"human\">Use A &lt; B</message> </project> <system-note>Be brief</system-note> </wake>";
        assert_eq!(read(wake), Some(Some("Use A < B".into())));
        let task = "<task-notification>\n<task-id>x</task-id>\n<summary>Done</summary>\n</task-notification>";
        assert_eq!(read(task), Some(Some("Done".into())));
        // A longer tag of the same beginning is another tag.
        assert_eq!(
            read("<wake><messages>no</messages><note>yes</note></wake>"),
            Some(Some("yes".into()))
        );
    }

    #[test]
    fn what_is_cut_or_not_wrapped_is_told_apart() {
        assert_eq!(read("<wake reason=\"mention\"> <message>Use A"), Some(None));
        for own in [
            "Fix <wake>",
            "<div class=\"a\">b</div>",
            "<wakeful>x",
            "<",
            "",
        ] {
            assert_eq!(read(own), None, "{own}");
        }
    }
}
