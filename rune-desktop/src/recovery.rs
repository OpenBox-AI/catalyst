//! Recovery is a separate read-only step. A probe is a point-in-time observation,
//! so a change during a read also invalidates its result.
use crate::{
    Desktop,
    data::Documents,
    runtime::guest::Standing,
    shell,
    startup::{Backup, Evidence, Probe, Route, decide},
    theme, tray,
};
use rune::{El, col};
use std::{
    sync::{
        atomic::{AtomicBool, Ordering},
        mpsc,
    },
    time::{Duration, Instant},
};

type Checked = Result<(Probe, Result<Documents, String>), Route>;

/// The state a read may start in.
fn admit(
    scope: Route,
    inspect: &mut impl FnMut() -> Result<Probe, String>,
) -> Result<Probe, Route> {
    let before = inspect().map_err(|_| Route::Unknown)?;
    if let Some(hold) = before.hold() {
        return Err(hold);
    }
    if scope != Route::Unknown && !before.permits(scope) {
        return Err(Route::Unknown);
    }
    Ok(before)
}
/// Whether nothing changed since. Only then may a result be used.
fn confirm(
    before: Probe,
    inspect: &mut impl FnMut() -> Result<Probe, String>,
) -> Result<(), Route> {
    let after = inspect().map_err(|_| Route::Unknown)?;
    if let Some(hold) = after.hold() {
        return Err(hold);
    }
    if before != after {
        return Err(Route::Unknown);
    }
    Ok(())
}

pub(crate) fn guarded_read(
    scope: Route,
    mut inspect: impl FnMut() -> Result<Probe, String>,
    read: impl FnOnce() -> Result<Documents, String>,
) -> Checked {
    let before = admit(scope, &mut inspect)?;
    let result = read();
    confirm(before, &mut inspect)?;
    Ok((before, result))
}

/// The same for a read that hands over its documents one by one. None is
/// shown before a look at the profile that began after it was read. What
/// arrives during that look shares the next one, and so does what arrives
/// within `linger`, for a reader who is not waiting.
pub(crate) fn guarded_parts(
    scope: Route,
    mut inspect: impl FnMut() -> Result<Probe, String>,
    cancel: &AtomicBool,
    linger: Duration,
    read: impl FnOnce(&mut dyn FnMut(Documents)) -> Result<Documents, String> + Send,
    mut show: impl FnMut(Documents),
) -> Checked {
    let before = admit(scope, &mut inspect)?;
    std::thread::scope(|threads| {
        let (sender, parts) = mpsc::channel::<Documents>();
        let reading = threads.spawn(move || {
            read(&mut |docs| {
                let _ = sender.send(docs);
            })
        });
        let mut checked = Ok(());
        while let Ok(mut docs) = parts.recv() {
            let until = Instant::now() + linger;
            while let Ok(mut more) =
                parts.recv_timeout(until.saturating_duration_since(Instant::now()))
            {
                docs.append(&mut more);
            }
            checked = confirm(before, &mut inspect);
            if checked.is_err() {
                // Nothing may go on reading, and nothing of it is used.
                cancel.store(true, Ordering::Release);
                break;
            }
            show(docs);
        }
        let result = reading
            .join()
            .unwrap_or_else(|_| Err("worker_stopped".into()));
        checked?;
        // Every document was confirmed. An answer without one was not.
        if !result.as_ref().is_ok_and(|docs| !docs.is_empty()) {
            confirm(before, &mut inspect)?;
        }
        Ok((before, result))
    })
}

impl Desktop {
    pub(crate) fn block_profile(&mut self, generation: u64, route: Route) {
        if generation != self.generation {
            return;
        }
        if route == Route::Unknown && crate::owner::hold(self) {
            // The setup is being changed. Nothing read meanwhile is used, and
            // what the page shows was read before.
            self.cancel
                .store(true, std::sync::atomic::Ordering::Release);
            self.background.stop();
            self.generation += 1;
            self.scan.stop();
            return;
        }
        // A concurrent Security Check can observe a recovery hold while a
        // page read is still running or its callback is already queued.
        self.cancel
            .store(true, std::sync::atomic::Ordering::Release);
        self.background.stop();
        crate::runtime::flight::abandon();
        self.shown = Default::default();
        self.generation += 1;
        self.changes.close();
        // No answer comes for what was being changed.
        self.settings.interrupted();
        self.task_editor = Default::default();
        self.archive = Default::default();
        self.workspace.close_restore();
        self.machine.reset_view();
        self.workspace.cancel_picker();
        crate::workspace::receipts::leave(self);
        self.scope = route;
        self.guest = false;
        self.in_setup = false;
        self.help = false;
        self.settings.dismiss_dialog();
        self.workspace.action = None;
        crate::workspace::inspector::close(self);
        crate::workspace::governance::cancel_cost(self);
        self.nav.resolve_leave(false);
        self.loading = false;
        self.docs.clear();
        self.discovery = None;
        self.last_scan = None;
        self.scan = Default::default();
        self.agents = Default::default();
        crate::history::finding::close(self);
        self.history = Default::default();
        self.archive = Default::default();
        self.badge = None;
        self.status = serde_json::Value::Null;
        self.error = None;
        tray::refresh(self);
        if matches!(route, Route::Elsewhere(_)) {
            crate::owner::disconnect(self)
        }
        // Only the owner can finish what is pending. A setup and a removal
        // have pages of their own for it.
        if matches!(
            route,
            Route::SetupRecovery | Route::BackupRecovery | Route::Uninstall
        ) && crate::owner::connect(self)
        {
            match route {
                Route::SetupRecovery => crate::setup::live::recover(self),
                Route::Uninstall => crate::owner::removal::resume(self),
                _ => {}
            }
        }
    }

    pub(crate) fn accept_discovery(
        &mut self,
        generation: u64,
        probe: Probe,
        docs: Result<Documents, String>,
    ) {
        if generation != self.generation {
            return;
        }
        let Ok(mut docs) = docs else {
            self.block_profile(generation, Route::Unknown);
            return;
        };
        let Some(setup) = docs.get_mut("setup") else {
            self.block_profile(generation, Route::Unknown);
            return;
        };
        if !probe.guest() && crate::owner::connect(self) {
            return crate::owner::open(self);
        }
        self.scope = probe.route(setup);
        // What was read in another state of the setup is not of this one.
        self.shown.forget();
        self.guest = probe.guest();
        if self.guest {
            crate::owner::disconnect(self)
        }
        match self.scope {
            Route::Ready | Route::Restored => {
                setup["setup_complete"] = (self.scope == Route::Ready).into();
                self.discovery = Some(setup.clone());
                self.in_setup = false;
                if self.scope == Route::Ready {
                    crate::workspace::live::profile_opened(self);
                    crate::feedback::delivery::offer(self);
                }
                self.refresh();
            }
            Route::Setup => {
                self.in_setup = true;
                self.accept(generation, Ok(docs))
            }
            route => self.block_profile(generation, route),
        }
    }

    /// The host found out how the setup of this computer stands.
    pub(crate) fn enter_owned(&mut self, backup: Backup, mut doc: serde_json::Value) {
        let done = doc["setup_complete"] == true;
        // What the CLI keeps to itself about a finished transaction is not
        // part of the decision. A pending one says so in its own field.
        if let Some(doc) = doc.as_object_mut() {
            doc.retain(|key, value| key != "transaction" || !value.is_null())
        }
        let route = decide(
            Some(&doc),
            Evidence {
                backup,
                uninstall_pending: Some(false),
                setup_pending: Some(false),
                receipt: Some(done),
                onboarding: Some(false),
                ready: Some(false),
            },
        );
        self.guest = false;
        match route {
            Route::Ready => self.enter_ready(doc),
            Route::Restored => {
                doc["setup_complete"] = false.into();
                self.scope = route;
                self.shown.forget();
                self.discovery = Some(doc);
                self.in_setup = false;
                self.refresh()
            }
            Route::Setup => {
                self.scope = route;
                self.in_setup = true;
                self.error = None;
                self.docs.insert("setup", doc);
            }
            route => self.block_profile(self.generation, route),
        }
    }
    pub(crate) fn enter_ready(&mut self, mut doc: serde_json::Value) {
        doc["setup_complete"] = true.into();
        self.scope = Route::Ready;
        self.shown.forget();
        self.guest = false;
        self.discovery = Some(doc);
        self.in_setup = false;
        crate::workspace::live::profile_opened(self);
        crate::feedback::delivery::offer(self);
        self.refresh()
    }

    fn retry_discovery(&mut self) {
        self.scope = Route::Unknown;
        self.in_setup = false;
        self.refresh()
    }
}
/// What the Catalyst app has to settle before this one can open its setup.
fn elsewhere(standing: Standing) -> (&'static str, &'static str) {
    match standing {
        Standing::Upgrading => (
            "Catalyst is updating",
            "The Catalyst app is updating its checks. Wait until it’s done, then try again.",
        ),
        Standing::Outdated => (
            "Update the Catalyst app first",
            "This test app is newer than the Catalyst app installed here. Update that app, then try again.",
        ),
        Standing::Newer => (
            "This test app is out of date",
            "The Catalyst app installed here is newer and saves its history differently. Get a newer test app. Nothing was opened or changed.",
        ),
        Standing::Apart => (
            "This isn’t the profile the Catalyst app set up",
            "Catalyst was started with its own data folder on a computer the Catalyst app already set up. Open it from Finder to use that setup.",
        ),
        _ => (
            "Finish setup in the Catalyst app",
            "This test app uses the setup of the Catalyst app. Open that app and finish or repair its setup, then try again.",
        ),
    }
}
pub fn view(s: &Desktop, dark: bool, width: f32) -> El {
    if let Some(page) = crate::owner::opening::view(s, dark, width) {
        return page;
    }
    let p = theme::Palette::new(dark);
    let panel = col()
        .w_full()
        .h_full()
        .center()
        .gap(16.)
        .padding(24.)
        .fill(p.background);
    if s.loading {
        return shell::with_leave(
            s,
            panel.child(
                shell::label("Checking local Catalyst data…", 14., 400., p.muted).role("status"),
            ),
            &theme::kit(dark),
        );
    }
    let (title, detail) = match s.scope {
        Route::Uninstall => (
            "Remove Catalyst",
            "Removal is still pending. Finish removal before opening this profile.",
        ),
        Route::SetupRecovery => (
            "Setup needs attention",
            "A previous setup needs to finish restoring changes.",
        ),
        Route::BackupRecovery => (
            "A restore was interrupted.",
            "Finish recovery before opening your restored data.",
        ),
        Route::Elsewhere(standing) => elsewhere(standing),
        _ => (
            "Couldn’t check local backup status",
            "Try checking your local Catalyst data again.",
        ),
    };
    let content = panel
        .child(shell::heading(title, p))
        .child(
            shell::label(detail, 14., 400., p.secondary_text)
                .max_w(384.)
                .wrap()
                .role("alert"),
        )
        .child(
            shell::button(&theme::kit(dark), "Retry loading", Desktop::retry_discovery)
                .key("retry-discovery"),
        );
    shell::with_leave(s, content, &theme::kit(dark))
}
