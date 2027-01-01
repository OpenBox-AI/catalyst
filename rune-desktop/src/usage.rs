//! The app usage events the shipping desktop app sends too: that the window
//! was opened, which screen it shows, and a few finished steps.
//!
//! The owner's own source holds the developer's choice in Settings → Privacy.
//! It accepts only fixed names and values, and keeps nothing while sharing is
//! off. A guest has no host, so nothing is counted there.
use crate::{Desktop, Section, owner, startup::Route};
use serde_json::{Value, json};

#[cfg(test)]
mod tests;

#[derive(Default)]
pub(crate) struct State {
    /// The window has the keyboard, and what the host last heard of that.
    focused: bool,
    told: bool,
    opened: bool,
    screen: Option<&'static str>,
    receipt: Option<String>,
    /// An agent that is getting its checks here for the first time.
    protecting: Option<String>,
}

impl Desktop {
    /// Counts one event. Nothing waits for it or shows how it ended.
    pub(crate) fn track(&self, name: &str, props: Value) {
        self.owner
            .send("analytics_track", json!({"name":name,"props":props}))
    }
}

/// Whether an agent runs under Catalyst's checks.
fn governed(s: &Desktop, provider: &str) -> bool {
    let mut tools = s.status["tools"].as_array().into_iter().flatten();
    tools.any(|t| t["provider"] == provider && t["governed"] == true && t["installed"] == true)
}

/// An agent is about to get its checks. One that has them already is only
/// having them changed.
pub(crate) fn protecting(s: &mut Desktop, provider: &str) {
    s.usage.protecting = (!governed(s, provider)).then(|| provider.to_owned());
}

pub(crate) fn focused(s: &mut Desktop, focused: bool) {
    s.usage.focused = focused;
}

/// Opening the window again counts again.
pub(crate) fn closed(s: &mut Desktop) {
    if s.usage.told {
        s.owner.tell(owner::Deed::Focus(false))
    }
    s.usage = State::default();
}

/// The app's pages are on screen, not setup, removal or a recovery.
fn in_window(s: &Desktop) -> bool {
    !s.closed
        && !s.in_setup
        && matches!(s.scope, Route::Ready | Route::Restored)
        && s.status.is_object()
        && !owner::removal::shown(s)
}

fn screen(s: &Desktop) -> &'static str {
    let section = s.nav.current();
    if section == Section::Workspace && s.filters.session.is_some() {
        return "session";
    }
    let id = section.menu_id();
    id.strip_prefix("section:").unwrap_or(id)
}

/// Reads what is on screen after each change of the window.
pub(crate) fn poll(s: &mut Desktop) {
    if s.closed || !s.owner.connected() {
        return;
    }
    if s.usage.focused != s.usage.told {
        s.usage.told = s.usage.focused;
        s.owner.tell(owner::Deed::Focus(s.usage.focused))
    }
    if !in_window(s) {
        s.usage.screen = None;
        return;
    }
    if !s.usage.opened {
        s.usage.opened = true;
        s.track("app_opened", json!({}))
    }
    let screen = screen(s);
    if s.usage.screen != Some(screen) {
        s.usage.screen = Some(screen);
        s.track("screen_viewed", json!({"screen":screen}))
    }
    if s.nav.current() != Section::Costs || s.filters.cost_item.is_none() {
        s.usage.receipt = None
    } else if !s.loading && s.docs.contains_key("receipt") && s.usage.receipt != s.filters.cost_item
    {
        s.usage.receipt = s.filters.cost_item.clone();
        s.track("finops_receipt_opened", json!({}))
    }
    // The status is read again once the agent was set up. Only what that says
    // counts, so a step that was refused or left does not.
    if owner::protect::protecting(s) {
        return;
    }
    if owner::protect::protect_error(s).is_some() {
        s.usage.protecting = None
    }
    if let Some(provider) = s.usage.protecting.take() {
        if governed(s, &provider) {
            s.track("agent_protected", json!({"provider":provider}))
        } else {
            s.usage.protecting = Some(provider)
        }
    }
}
