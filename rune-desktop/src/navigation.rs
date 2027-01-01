//! Per-window Catalyst navigation. The host owns persistence and native menu delivery.

#[derive(Clone, Copy, Debug, Default, Eq, Hash, PartialEq)]
pub enum Section {
    #[default]
    Overview,
    Decisions,
    Workspace,
    Activity,
    Costs,
    Rules,
    Agents,
    Resources,
    Storage,
    Vault,
    Settings,
}

use Section::*;

/// Numbered menu order (1..9, 0), followed by the separate Settings item.
pub const ALL: [Section; 11] = [
    Overview, Decisions, Workspace, Activity, Costs, Rules, Agents, Resources, Storage, Vault,
    Settings,
];

impl Section {
    fn descriptor(self) -> (&'static str, &'static str) {
        match self {
            Overview => ("Overview", "section:overview"),
            Decisions => ("Decisions", "section:attention"),
            Workspace => ("Workspace", "section:sessions"),
            Activity => ("Activity", "section:activity"),
            Costs => ("Costs", "section:finops"),
            Rules => ("Rules", "section:rules"),
            Agents => ("Agents", "section:protection"),
            Resources => ("Resources", "section:resources"),
            Storage => ("Storage", "section:storage"),
            Vault => ("Vault", "section:vault"),
            Settings => ("Settings", "settings"),
        }
    }

    pub fn label(self) -> &'static str {
        self.descriptor().0
    }

    pub fn menu_id(self) -> &'static str {
        self.descriptor().1
    }

    pub fn from_menu(id: &str) -> Option<Self> {
        ALL.into_iter().find(|s| s.menu_id() == id)
    }

    pub fn sidebar(self) -> Self {
        match self {
            Resources | Storage | Vault => Settings,
            _ => self,
        }
    }
}

/// Browser fixture accelerators. Native edit and application commands belong to the host.
pub fn shortcut_command(
    key: &str,
    meta: bool,
    ctrl: bool,
    alt: bool,
    shift: bool,
) -> Option<&'static str> {
    if !meta || alt || shift {
        return None;
    }
    if ctrl {
        return key.eq_ignore_ascii_case("s").then_some("toggle-sidebar");
    }
    match key.as_bytes() {
        [digit @ b'1'..=b'9'] => Some(ALL[(digit - b'1') as usize].menu_id()),
        b"0" => Some(Vault.menu_id()),
        b"," => Some(Settings.menu_id()),
        b"f" | b"F" => Some("find"),
        b"r" | b"R" => Some("refresh"),
        b"n" | b"N" => Some("new-rule"),
        b"o" | b"O" => Some("choose-repository"),
        _ => None,
    }
}

#[derive(Debug, Clone, Copy, Eq, PartialEq)]
pub enum WindowState {
    Loading,
    Setup,
    SetupWithBackup,
    Ready,
}

#[derive(Debug, Clone, Copy)]
enum Move {
    Go(Section),
    Back,
    Forward,
    Rule(&'static str),
    ProductTour,
}

#[derive(Debug, Clone)]
pub struct Navigation {
    windows: bool,
    window: WindowState,
    startup: Option<String>,
    command: Option<String>,
    current: Section,
    past: Vec<Section>,
    future: Vec<Section>,
    dirty: bool,
    held: Option<Move>,
    hidden: bool,
    rail_chosen: bool,
}

impl Default for Navigation {
    fn default() -> Self {
        Self::new(cfg!(windows))
    }
}

impl Navigation {
    pub fn new(windows: bool) -> Self {
        Self {
            windows,
            window: WindowState::Ready,
            startup: None,
            command: None,
            current: Overview,
            past: Vec::new(),
            future: Vec::new(),
            dirty: false,
            held: None,
            hidden: false,
            rail_chosen: false,
        }
    }

    pub fn current(&self) -> Section {
        self.current
    }
    pub fn sidebar_hidden(&self) -> bool {
        self.hidden
    }
    pub fn rail(&self, width: f32) -> bool {
        width <= 900. || self.rail_chosen
    }
    pub fn rail_chosen(&self) -> bool {
        self.rail_chosen
    }
    /// The host offers this action only above the forced rail breakpoint.
    pub fn toggle_rail(&mut self) {
        self.rail_chosen = !self.rail_chosen;
    }

    pub fn go(&mut self, section: Section) {
        self.request(Move::Go(section));
    }
    pub fn back(&mut self) {
        self.request(Move::Back);
    }
    pub fn forward(&mut self) {
        self.request(Move::Forward);
    }
    pub fn set_dirty(&mut self, dirty: bool) {
        self.dirty = dirty;
    }
    pub fn pending(&self) -> Option<Section> {
        self.destination(self.held?)
    }

    /// Confirm only after a successful save or explicit discard. Cancellation keeps the edits.
    pub fn resolve_leave(&mut self, leave: bool) {
        if let Some(action) = self.held.take()
            && leave
        {
            self.dirty = false;
            self.request(action);
        }
    }

    fn destination(&self, action: Move) -> Option<Section> {
        match action {
            Move::Go(section) => Some(section),
            Move::Back => self.past.last().copied(),
            Move::Forward => self.future.last().copied(),
            Move::Rule(_) => Some(Rules),
            Move::ProductTour => Some(Overview),
        }
    }

    fn request(&mut self, action: Move) {
        let Some(target) = self.destination(action) else {
            return;
        };
        if self.window != WindowState::Ready
            || self.held.is_some()
            || (self.windows && target == Vault)
        {
            return;
        }
        if self.dirty && (target != self.current || !matches!(action, Move::Go(_))) {
            self.held = Some(action);
            return;
        }
        if target != self.current {
            match action {
                Move::Back => {
                    self.past.pop();
                    self.future.push(self.current);
                }
                Move::Forward => {
                    self.future.pop();
                    self.past.push(self.current);
                }
                _ => {
                    self.past.push(self.current);
                    self.future.clear();
                }
            }
            self.current = target;
        }
        self.command = match action {
            Move::Rule(id) => Some(id.to_owned()),
            Move::ProductTour => {
                self.hidden = false;
                Some("tour:product".to_owned())
            }
            _ => None,
        };
    }

    pub fn set_window(&mut self, state: WindowState) {
        self.window = state;
        if state != WindowState::Loading
            && let Some(id) = self.startup.take()
        {
            self.command(&id);
        }
    }

    /// Commands for screens and dialogs are consumed by the host after navigation.
    pub fn take_command(&mut self) -> Option<String> {
        self.command.take()
    }

    pub fn command(&mut self, id: &str) {
        if matches!(id, "about" | "feedback" | "updates") {
            self.command = Some(id.to_owned());
            return;
        }
        match self.window {
            WindowState::Loading => {
                self.startup = Some(id.to_owned());
                return;
            }
            WindowState::SetupWithBackup if id == "settings" => {
                self.command = Some(id.to_owned());
                return;
            }
            WindowState::Setup | WindowState::SetupWithBackup => return,
            WindowState::Ready => {}
        }
        if let Some(section) = Section::from_menu(id) {
            self.go(section);
            return;
        }
        match id {
            "toggle-sidebar" => self.hidden = !self.hidden,
            "new-rule" => self.request(Move::Rule("new-rule")),
            "choose-repository" => self.request(Move::Rule("choose-repository")),
            "tour:product" => self.request(Move::ProductTour),
            "find"
            | "refresh"
            | "tour:page"
            | "recheck-rules"
            | "finops-filters"
            | "session:edit-goal"
            | "session:add-rule"
            | "session:protect-files"
            | "session:release" => self.command = Some(id.to_owned()),
            _ if id
                .strip_prefix("finops-column:")
                .is_some_and(|name| !name.is_empty()) =>
            {
                self.command = Some(id.to_owned())
            }
            _ => {}
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn browser_shortcuts_match_native_section_ids_and_settings_tabs() {
        let expected = [
            ('1', Overview, "section:overview"),
            ('2', Decisions, "section:attention"),
            ('3', Workspace, "section:sessions"),
            ('4', Activity, "section:activity"),
            ('5', Costs, "section:finops"),
            ('6', Rules, "section:rules"),
            ('7', Agents, "section:protection"),
            ('8', Resources, "section:resources"),
            ('9', Storage, "section:storage"),
            ('0', Vault, "section:vault"),
            (',', Settings, "settings"),
        ];
        for (i, (key, section, id)) in expected.into_iter().enumerate() {
            assert_eq!(ALL[i], section);
            assert_eq!(section.label(), format!("{section:?}"));
            assert_eq!(section.sidebar(), if i >= 7 { Settings } else { section });
            assert_eq!(
                shortcut_command(&key.to_string(), true, false, false, false),
                Some(id)
            );
            assert_eq!(Section::from_menu(id), Some(section));
        }
        assert_eq!(Section::from_menu("section:settings"), None);
        assert_eq!(Section::from_menu("section:costs"), None);
    }

    #[test]
    fn browser_command_modifiers_do_not_steal_other_keys() {
        for (key, id) in [
            ("N", "new-rule"),
            ("o", "choose-repository"),
            ("r", "refresh"),
            ("F", "find"),
        ] {
            assert_eq!(shortcut_command(key, true, false, false, false), Some(id));
            assert_eq!(shortcut_command(key, true, true, false, false), None);
            assert_eq!(shortcut_command(key, false, true, false, false), None);
            assert_eq!(shortcut_command(key, true, false, true, false), None);
            assert_eq!(shortcut_command(key, true, false, false, true), None);
        }
        assert_eq!(
            shortcut_command("s", true, true, false, false),
            Some("toggle-sidebar")
        );
        assert_eq!(shortcut_command("s", true, false, false, false), None);
    }

    #[test]
    fn forced_rail_and_hidden_sidebar_preserve_choice() {
        let mut n = Navigation::default();
        for width in [720., 899., 900., 901., 1100., 1440.] {
            assert_eq!(n.rail(width), width <= 900.);
        }
        assert!(!n.rail_chosen());
        n.toggle_rail();
        n.command("toggle-sidebar");
        assert!(n.sidebar_hidden());
        n.command("toggle-sidebar");
        assert!(!n.sidebar_hidden());
        assert!(n.rail(1440.));
    }

    #[test]
    fn cancelled_back_preserves_history_and_new_navigation_branches() {
        let mut n = Navigation::default();
        assert_eq!(n.current(), Overview);
        n.go(Workspace);
        n.go(Settings);
        n.set_dirty(true);
        n.go(Settings);
        assert_eq!(n.pending(), None);
        n.back();
        assert_eq!(n.pending(), Some(Workspace));
        assert_eq!(n.current(), Settings);
        n.resolve_leave(false);
        n.back();
        assert_eq!(n.pending(), Some(Workspace));
        n.resolve_leave(true);
        assert_eq!(n.current(), Workspace);
        n.forward();
        assert_eq!(n.current(), Settings);
        n.back();
        n.go(Costs);
        n.forward();
        assert_eq!(n.current(), Costs);
    }

    #[test]
    fn rule_commands_wait_for_leave_and_are_consumed_once() {
        let mut n = Navigation::default();
        n.go(Settings);
        n.set_dirty(true);
        n.command("choose-repository");
        assert_eq!(n.pending(), Some(Rules));
        assert_eq!(n.take_command(), None);
        n.resolve_leave(false);
        n.command("new-rule");
        n.resolve_leave(true);
        assert_eq!(n.current(), Rules);
        assert_eq!(n.take_command().as_deref(), Some("new-rule"));
        assert_eq!(n.take_command(), None);
        n.command("choose-repository");
        n.go(Activity);
        assert_eq!(n.take_command(), None);
    }

    #[test]
    fn startup_holds_only_last_command_and_drops_it_if_setup_is_required() {
        let mut n = Navigation::default();
        n.set_window(WindowState::Loading);
        n.command("section:attention");
        n.command("section:finops");
        assert_eq!(n.current(), Overview);
        n.command("about");
        assert_eq!(n.take_command().as_deref(), Some("about"));
        n.set_window(WindowState::Ready);
        assert_eq!(n.current(), Costs);
        n.set_window(WindowState::Loading);
        n.command("section:rules");
        n.set_window(WindowState::Setup);
        n.command("section:sessions");
        n.set_window(WindowState::Ready);
        assert_eq!(n.current(), Costs);
    }

    #[test]
    fn setup_only_forwards_settings_when_backup_is_available() {
        let mut n = Navigation::default();
        n.set_window(WindowState::Setup);
        n.command("settings");
        assert_eq!(n.take_command(), None);
        n.set_window(WindowState::SetupWithBackup);
        n.command("settings");
        assert_eq!(n.take_command().as_deref(), Some("settings"));
        assert_eq!(n.current(), Overview);
    }

    #[test]
    fn product_tour_restores_overview_and_sidebar_after_confirmation() {
        let mut n = Navigation::default();
        n.go(Settings);
        n.command("toggle-sidebar");
        n.set_dirty(true);
        n.command("tour:product");
        assert!(n.sidebar_hidden());
        assert_eq!(n.take_command(), None);
        n.resolve_leave(true);
        assert_eq!(n.current(), Overview);
        assert!(!n.sidebar_hidden());
        assert_eq!(n.take_command().as_deref(), Some("tour:product"));
    }

    #[test]
    fn costs_columns_preserve_names_and_reject_empty_payloads() {
        let mut n = Navigation::default();
        n.go(Costs);
        n.command("finops-column:");
        assert_eq!(n.take_command(), None);
        n.command("finops-column:Input tokens");
        assert_eq!(
            n.take_command().as_deref(),
            Some("finops-column:Input tokens")
        );
    }

    #[test]
    fn unavailable_windows_tabs_are_ignored_before_leave_prompt() {
        let mut n = Navigation::new(true);
        n.go(Settings);
        n.set_dirty(true);
        n.command("section:vault");
        n.go(Vault);
        assert_eq!(n.pending(), None);
        // Runaway protection is on this page, on Windows too.
        n.go(Resources);
        assert_eq!(n.pending(), Some(Resources));
        n.resolve_leave(false);
        n.go(Storage);
        assert_eq!(n.pending(), Some(Storage));
    }
}
