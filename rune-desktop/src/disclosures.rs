//! What Catalyst sends and saves, in the words of the Catalyst app
//! (what-is-sent.tsx and Analytics.tsx). Setup and Settings both read them
//! here, so the two can never say different things.

/// Setup's one line: sharing starts on, and where to turn it off.
pub(crate) const ANALYTICS_NOTICE: &str = "Catalyst shares app analytics by default, never your code or prompts. To turn this off, go to Settings → Privacy → Share app analytics.";

pub(crate) const ANALYTICS_COUNTED: &str = "Catalyst uses Google Analytics to count which screens you use and whether setup works. It uses a random ID for this install, and never sends your code, prompts or file names. (Details: app opens, setup steps, tours, checked agents, chats, Security Checks, decisions, rule changes, cost views and feedback.) Off: Catalyst stops sending usage data.";

/// Each row of What is sent?: its key, its title and what it says. Saving and
/// sending chat content are on by default, so the rows say what turning them
/// off changes.
pub(crate) fn sent(
    provider: &str,
    device: &str,
    organization: bool,
    analytics: bool,
) -> Vec<(&'static str, String, String)> {
    let mut rows = vec![
        (
            "sent-model",
            "Your model provider".to_owned(),
            format!(
                "{provider} gets your prompts, with passwords and keys hidden, to work out your goal and rules. Catalyst may miss some private details. This uses your plan’s allowance."
            ),
        ),
        (
            "sent-device",
            format!("On this {device}"),
            format!(
                "Jev, a model downloaded to this {device}, helps check actions. Prompts, replies, commands and file text are saved here unless you turn off Save chat content in Settings › Privacy. Saved records and command line sign-ins aren’t encrypted."
            ),
        ),
    ];
    if analytics {
        rows.push(("sent-analytics", "App analytics".into(), "OpenBox receives counts of the screens and features you use through Google Analytics, under a random ID for this install. Never your code, prompts or file names. Turn it off in Settings → Privacy.".into()));
    }
    rows.push(if organization {
        ("sent-organization", "Your organization".into(), "Your organization may receive account details, tool names, operations and file paths even when optional reporting is off. Unless you turn off Send prompts and command text, your code, prompts and commands are also shared, sometimes in full.".into())
    } else {
        ("sent-personal", "Personal use".into(), "Your history isn’t sent to OpenBox. Your agent still talks to its own AI provider as usual.".into())
    });
    rows
}
