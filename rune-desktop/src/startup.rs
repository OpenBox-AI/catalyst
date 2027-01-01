//! Cold-start routing before any ordinary Workspace reads. This is a pure
//! decision over evidence for one profile. It never opens another app's state.
//! See Shell.tsx, setup.rs::record_prerequisites and cli.rs::restored_workspace_read.
use crate::runtime::guest::Standing;
use serde_json::Value;

#[derive(Clone, Copy, Debug, Default, Eq, PartialEq, serde::Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Backup {
    #[default]
    Unknown,
    Clear,
    Restored,
    Recovery,
    /// Only the status request failed. An interrupted recovery is Recovery.
    Failed,
}

#[derive(Clone, Copy, Debug, Default)]
pub struct Evidence {
    pub backup: Backup,
    pub uninstall_pending: Option<bool>,
    /// Optional journal-only setup pending result, available even if the
    /// prerequisites command failed while loading provider configuration.
    pub setup_pending: Option<bool>,
    /// A verified completion receipt for this installation and profile.
    pub receipt: Option<bool>,
    pub onboarding: Option<bool>,
    /// Previous native readiness for the same setup generation.
    pub ready: Option<bool>,
}

#[derive(Clone, Copy, Debug, Default, Eq, PartialEq)]
pub enum Route {
    #[default]
    /// Keep ordinary reads and writes closed until discovery succeeds.
    Unknown,
    Uninstall,
    BackupRecovery,
    SetupRecovery,
    Setup,
    /// Only the restricted restored-history reads are eligible. A normal
    /// index refresh, model request or new chat still requires setup.
    Restored,
    Ready,
    /// The Catalyst app owns the setup here, and something about it has to be
    /// settled there first.
    Elsewhere(Standing),
}

/// Journal and receipt evidence must come from the host. The versioned CLI
/// prerequisites document cannot certify its own setup completion. A browser
/// fixture supplies an unversioned platform object and explicit backup state.
pub fn decide(setup: Option<&Value>, evidence: Evidence) -> Route {
    if evidence.uninstall_pending == Some(true) {
        return Route::Uninstall;
    }
    if evidence.setup_pending == Some(true)
        || setup.is_some_and(|doc| doc["recovery_required"] == true)
    {
        return Route::SetupRecovery;
    }
    if evidence.backup == Backup::Recovery {
        return Route::BackupRecovery;
    }
    if evidence.uninstall_pending != Some(false) || evidence.backup == Backup::Unknown {
        return Route::Unknown;
    }
    let Some(doc) = setup else {
        return Route::Unknown;
    };
    let platform = doc.get("schema_version").is_none()
        && doc["setup_complete"].is_boolean()
        && evidence.setup_pending == Some(false);
    if (!platform && (doc["schema_version"] != 1 || doc["recovery_required"] != false))
        || doc
            .get("recovery_required")
            .is_some_and(|v| !v.is_boolean())
        || doc
            .get("protection_suspended")
            .is_some_and(|v| !v.is_boolean())
        || doc.get("transaction").is_some()
        || !doc["checker_options"].is_array()
    {
        return Route::Unknown;
    }
    let Some(tools) = doc["tools"].as_array() else {
        return Route::Unknown;
    };
    if tools.iter().any(|tool| {
        tool["provider"].as_str().is_none_or(str::is_empty)
            || !tool["governed"].is_boolean()
            || !tool["selected"].is_boolean()
    }) {
        return Route::Unknown;
    }
    let suspended = doc["protection_suspended"] == true;
    let field = if suspended { "selected" } else { "governed" };
    let eligible = tools.iter().any(|tool| tool[field] == true);
    let verified = eligible && evidence.receipt == Some(true);
    match evidence.backup {
        Backup::Failed if !verified => Route::Unknown,
        Backup::Restored if !verified => Route::Restored,
        _ if verified => Route::Ready,
        Backup::Clear if !eligible => Route::Setup,
        Backup::Clear
            if suspended || evidence.onboarding == Some(true) || evidence.ready == Some(true) =>
        {
            Route::Ready
        }
        Backup::Clear
            if evidence.receipt == Some(false)
                && evidence.onboarding == Some(false)
                && evidence.ready == Some(false) =>
        {
            Route::Setup
        }
        _ => Route::Unknown,
    }
}

// This private protocol cannot supply an installation receipt. Recovery clearance
// only allows subsequent discovery to run.
#[derive(Clone, Copy, Debug, Eq, PartialEq, serde::Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Probe {
    schema_version: u8,
    backup: Backup,
    setup_pending: Option<bool>,
    uninstall_pending: Option<bool>,
    /// Learned by this app, never read from the command's answer.
    #[serde(skip)]
    pub standing: Standing,
}

impl Probe {
    pub fn guest(self) -> bool {
        self.standing == Standing::Guest
    }
    pub fn parse(bytes: &[u8]) -> Result<Self, String> {
        if bytes.len() > 4096 {
            return Err("invalid_probe".into());
        }
        let value: Self = serde_json::from_slice(bytes).map_err(|_| "invalid_probe")?;
        if value.schema_version != 1 || value.backup == Backup::Failed {
            return Err("invalid_probe".into());
        }
        Ok(value)
    }
    pub fn hold(self) -> Option<Route> {
        if self.uninstall_pending == Some(true) {
            return Some(Route::Uninstall);
        }
        if self.setup_pending == Some(true) {
            return Some(Route::SetupRecovery);
        }
        if self.backup == Backup::Recovery {
            return Some(Route::BackupRecovery);
        }
        if self.setup_pending != Some(false)
            || self.uninstall_pending != Some(false)
            || !matches!(self.backup, Backup::Clear | Backup::Restored)
        {
            return Some(Route::Unknown);
        }
        if !matches!(self.standing, Standing::Owner | Standing::Guest) {
            return Some(Route::Elsewhere(self.standing));
        }
        None
    }
    pub fn permits(self, scope: Route) -> bool {
        self.hold().is_none()
            && match (scope, self.backup) {
                // The owner of a guest's setup finished it after the restore.
                (Route::Ready, Backup::Restored) => self.guest(),
                (Route::Restored, Backup::Restored) => !self.guest(),
                (Route::Ready, Backup::Clear) => true,
                _ => false,
            }
    }
    pub fn route(self, setup: &Value) -> Route {
        if let Some(route) = self.hold() {
            return route;
        }
        let route = decide(
            Some(setup),
            Evidence {
                backup: self.backup,
                setup_pending: self.setup_pending,
                uninstall_pending: self.uninstall_pending,
                // Only a guest may lean on the Catalyst app's receipt, and only
                // together with the agents this CLI reports as checked.
                receipt: Some(self.guest()),
                onboarding: Some(false),
                ready: Some(false),
            },
        );
        match route {
            // A guest never sets up or repairs what it does not own.
            Route::Ready | Route::Unknown => route,
            _ if self.guest() => Route::Elsewhere(Standing::Unfinished),
            _ => route,
        }
    }
}
#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn fresh() -> Evidence {
        Evidence {
            backup: Backup::Clear,
            uninstall_pending: Some(false),
            receipt: Some(false),
            onboarding: Some(false),
            ready: Some(false),
            setup_pending: None,
        }
    }

    fn prerequisites(governed: bool) -> Value {
        json!({
            "schema_version": 1,
            "tools": [{"provider":"claude-code","installed":true,"selected":true,"governed":governed}],
            "checker_options": [],
            "recovery_required": false
        })
    }

    #[test]
    fn a_governed_agent_does_not_prove_setup_finished() {
        let mut doc = prerequisites(true);
        assert_eq!(decide(Some(&doc), Evidence::default()), Route::Unknown);
        assert_eq!(decide(Some(&doc), fresh()), Route::Setup);
        doc["setup_complete"] = json!(true);
        assert_eq!(decide(Some(&doc), fresh()), Route::Setup);
        assert_eq!(
            decide(
                Some(&doc),
                Evidence {
                    receipt: None,
                    ..fresh()
                }
            ),
            Route::Unknown
        );
        for e in [
            Evidence {
                receipt: Some(true),
                ..fresh()
            },
            Evidence {
                onboarding: Some(true),
                ..fresh()
            },
            Evidence {
                ready: Some(true),
                ..fresh()
            },
        ] {
            assert_eq!(decide(Some(&doc), e), Route::Ready);
        }
    }

    #[test]
    fn pause_uses_selection_and_lost_protection_reopens_setup() {
        let mut doc = prerequisites(false);
        let prior = Evidence {
            receipt: Some(true),
            onboarding: Some(true),
            ..fresh()
        };
        assert_eq!(decide(Some(&doc), prior), Route::Setup);
        doc["protection_suspended"] = json!(true);
        assert_eq!(decide(Some(&doc), fresh()), Route::Ready);
        doc["tools"][0]["selected"] = json!(false);
        assert_eq!(decide(Some(&doc), prior), Route::Setup);
    }

    #[test]
    fn recovery_and_uninstall_precede_workspace_reads() {
        let mut doc = prerequisites(true);
        let backup = Evidence {
            backup: Backup::Recovery,
            ..fresh()
        };
        assert_eq!(decide(None, backup), Route::BackupRecovery);
        assert_eq!(
            decide(
                None,
                Evidence {
                    setup_pending: Some(true),
                    ..fresh()
                }
            ),
            Route::SetupRecovery
        );
        doc["recovery_required"] = json!(true);
        assert_eq!(decide(Some(&doc), backup), Route::SetupRecovery);
        assert_eq!(
            decide(
                Some(&doc),
                Evidence {
                    uninstall_pending: Some(true),
                    ..backup
                }
            ),
            Route::Uninstall
        );
        assert_eq!(
            decide(
                Some(&doc),
                Evidence {
                    backup: Backup::Restored,
                    ..fresh()
                }
            ),
            Route::SetupRecovery
        );
    }

    #[test]
    fn only_a_receipt_promotes_restored_history_to_full_access() {
        let restored = Evidence {
            backup: Backup::Restored,
            onboarding: Some(true),
            ready: Some(true),
            ..fresh()
        };
        assert_eq!(
            decide(Some(&prerequisites(true)), restored),
            Route::Restored
        );
        let verified = Evidence {
            receipt: Some(true),
            ..restored
        };
        assert_eq!(decide(Some(&prerequisites(true)), verified), Route::Ready);
        assert_eq!(
            decide(Some(&prerequisites(false)), verified),
            Route::Restored
        );
        let browser = json!({"tools":[],"checker_options":[],"setup_complete":false});
        assert_eq!(
            decide(
                Some(&browser),
                Evidence {
                    setup_pending: Some(false),
                    ..restored
                }
            ),
            Route::Restored
        );
    }

    #[test]
    fn missing_or_malformed_discovery_never_grants_access() {
        let verified = Evidence {
            receipt: Some(true),
            ..fresh()
        };
        let doc = prerequisites(true);
        assert_eq!(decide(None, verified), Route::Unknown);
        for bad in [
            json!({"schema_version":1,"tools":[]}),
            json!({"schema_version":1,"tools":[{"governed":true}],"recovery_required":false}),
            json!({"schema_version":1,"tools":[],"recovery_required":"false"}),
            json!({"schema_version":2,"tools":[],"recovery_required":false}),
        ] {
            assert_eq!(decide(Some(&bad), verified), Route::Unknown);
        }
        assert_eq!(
            decide(
                Some(&doc),
                Evidence {
                    uninstall_pending: None,
                    ..verified
                }
            ),
            Route::Unknown
        );
        assert_eq!(
            decide(
                Some(&doc),
                Evidence {
                    backup: Backup::Unknown,
                    ..verified
                }
            ),
            Route::Unknown
        );
        assert_eq!(
            decide(
                Some(&doc),
                Evidence {
                    backup: Backup::Failed,
                    ..fresh()
                }
            ),
            Route::Unknown
        );
        assert_eq!(
            decide(
                Some(&doc),
                Evidence {
                    backup: Backup::Failed,
                    ..verified
                }
            ),
            Route::Ready
        );
    }
}

#[cfg(test)]
mod probe_tests {
    use super::*;

    fn parse(json: &str) -> Probe {
        Probe::parse(json.as_bytes()).unwrap()
    }

    #[test]
    fn discovery_is_never_started_when_probe_cannot_establish_safe_access() {
        for (wire, route) in [
            (
                r#"{"schema_version":1,"backup":"unknown","setup_pending":false,"uninstall_pending":false}"#,
                Route::Unknown,
            ),
            (
                r#"{"schema_version":1,"backup":"recovery","setup_pending":false,"uninstall_pending":false}"#,
                Route::BackupRecovery,
            ),
            (
                r#"{"schema_version":1,"backup":"clear","setup_pending":null,"uninstall_pending":false}"#,
                Route::Unknown,
            ),
            (
                r#"{"schema_version":1,"backup":"clear","setup_pending":false,"uninstall_pending":null}"#,
                Route::Unknown,
            ),
            (
                r#"{"schema_version":1,"backup":"recovery","setup_pending":true,"uninstall_pending":false}"#,
                Route::SetupRecovery,
            ),
            (
                r#"{"schema_version":1,"backup":"unknown","setup_pending":true,"uninstall_pending":true}"#,
                Route::Uninstall,
            ),
        ] {
            assert_eq!(parse(wire).hold(), Some(route));
        }
    }

    #[test]
    fn wire_version_shape_and_single_document_are_strict() {
        let raw = r#"{"schema_version":1,"backup":"clear","setup_pending":false,"uninstall_pending":false}"#;
        assert_eq!(parse(raw).hold(), None);
        for bad in [
            raw.replace(":1,", ":2,"),
            raw.replace("clear", "okay"),
            raw.replace("false", "0"),
            format!("{raw}\n{raw}"),
            raw.replace("{", r#"{"schema_version":1,"#),
            raw.replace("{", r#"{"ready":true,"#),
        ] {
            assert!(Probe::parse(bad.as_bytes()).is_err())
        }
        assert!(Probe::parse(&[b' '; 4097]).is_err());
    }

    #[test]
    fn recovery_clearance_does_not_grant_installation_or_resume_authority() {
        let setup = serde_json::json!({"schema_version":1,"tools":[{"selected":true,"governed":true,"provider":"codex"}],"recovery_required":false,"checker_options":[],"setup_complete":true});
        let clear = parse(
            r#"{"schema_version":1,"backup":"clear","setup_pending":false,"uninstall_pending":false}"#,
        );
        let archive = parse(
            r#"{"schema_version":1,"backup":"restored","setup_pending":false,"uninstall_pending":false}"#,
        );
        assert_eq!(clear.route(&setup), Route::Setup);
        assert_eq!(archive.route(&setup), Route::Restored);
        assert!(!archive.permits(Route::Ready));
        assert!(!clear.permits(Route::Restored));
        assert!(!archive.permits(Route::BackupRecovery));
    }

    #[test]
    fn a_guest_opens_only_a_setup_that_checks_an_agent() {
        let doc = |governed: bool, suspended: bool| {
            serde_json::json!({"schema_version":1,"recovery_required":false,"checker_options":[],
                "protection_suspended":suspended,
                "tools":[{"selected":true,"governed":governed,"provider":"codex"}]})
        };
        for backup in ["clear", "restored"] {
            let mut probe = parse(&format!(
                r#"{{"schema_version":1,"backup":"{backup}","setup_pending":false,"uninstall_pending":false}}"#
            ));
            probe.standing = Standing::Guest;
            assert_eq!(probe.route(&doc(true, false)), Route::Ready);
            assert_eq!(probe.route(&doc(false, true)), Route::Ready);
            assert!(probe.permits(Route::Ready) && !probe.permits(Route::Restored));
            // Never Setup, Restored or a recovery of its own.
            for bad in [doc(false, false), {
                let mut doc = doc(true, false);
                doc["recovery_required"] = true.into();
                doc
            }] {
                assert_eq!(
                    probe.route(&bad),
                    Route::Elsewhere(Standing::Unfinished),
                    "{backup}"
                );
            }
        }
    }

    #[test]
    fn whatever_the_catalyst_app_has_to_settle_closes_reads_and_changes() {
        for standing in [
            Standing::Upgrading,
            Standing::Unfinished,
            Standing::Outdated,
            Standing::Newer,
            Standing::Apart,
        ] {
            let mut probe = parse(
                r#"{"schema_version":1,"backup":"clear","setup_pending":false,"uninstall_pending":false}"#,
            );
            probe.standing = standing;
            assert_eq!(probe.hold(), Some(Route::Elsewhere(standing)));
            assert!(!probe.permits(Route::Ready));
        }
        // The command itself cannot claim to be a guest.
        assert!(Probe::parse(br#"{"schema_version":1,"backup":"clear","setup_pending":false,"uninstall_pending":false,"standing":"guest"}"#).is_err());
    }
}
