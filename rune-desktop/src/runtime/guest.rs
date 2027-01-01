//! Using a setup that the Catalyst app finished and still owns.
//!
//! A guest runs the CLI that app installed and never installs, upgrades,
//! signs in, pauses, restores a backup or removes anything. The setup receipt
//! is evidence beside the CLI's own report, never proof by itself. Everything
//! here only reads, except this app's own note that it is a guest.
use super::{Failure, regular_program};
use serde_json::{Value, json};
use std::{
    fs,
    io::Read,
    path::{Path, PathBuf},
    sync::Mutex,
    time::SystemTime,
};

pub const OWNER_ONLY: &str = "Use the Catalyst app for this.";
/// The Catalyst app's own folder, named by its bundle identifier.
const APP: &str = crate::identity::CATALYST;
const RECEIPT: &str = "setup-complete.json";
/// Left while the Catalyst app replaces its helper and services.
const UPGRADING: &str = "desktop-upgrade-pending.json";
const NOTE: &str = "guest.json";
const CLAIM: &str = "owner.json";

/// How this app stands to the setup on this computer.
#[derive(Clone, Copy, Debug, Default, Eq, PartialEq)]
pub enum Standing {
    /// No Catalyst app has worked here, so this one may set up.
    #[default]
    Owner,
    Guest,
    /// The Catalyst app is replacing its helper. It goes first.
    Upgrading,
    /// The Catalyst app has not finished setup, or its setup is gone.
    Unfinished,
    /// The installed helper keeps an older or different kind of store.
    Outdated,
    /// The installed helper is newer than this app understands.
    Newer,
    /// Another data folder was named, but the setup belongs to the usual one.
    Apart,
}

pub struct Places {
    /// The Catalyst app's folder for its own state.
    pub app: PathBuf,
    /// The local Catalyst data.
    pub data: PathBuf,
    /// The CLI hooks and services start.
    pub installed: PathBuf,
    /// This app's own folder.
    pub own: Option<PathBuf>,
    /// The data folder was named by the environment.
    pub moved: bool,
}

impl Places {
    pub fn here() -> Option<Self> {
        let var = |name| std::env::var_os(name).filter(|v| !v.is_empty());
        let home = PathBuf::from(var(if cfg!(windows) { "USERPROFILE" } else { "HOME" })?);
        let usual = home.join(".openbox");
        let named = var("OPENBOX_HOME").map(PathBuf::from);
        let app = if cfg!(target_os = "macos") {
            home.join("Library/Application Support")
        } else if cfg!(windows) {
            PathBuf::from(var("APPDATA")?)
        } else {
            var("XDG_DATA_HOME").map_or_else(|| home.join(".local/share"), PathBuf::from)
        };
        Some(Self {
            app: app.join(APP),
            moved: named.as_ref().is_some_and(|path| *path != usual),
            data: named.unwrap_or(usual),
            installed: home
                .join(".local/bin")
                .join(format!("openbox{}", std::env::consts::EXE_SUFFIX)),
            own: crate::preferences::directory(),
        })
    }
}

/// One small file, never through a link and never anything but a file.
fn small(path: &Path) -> Result<Option<Vec<u8>>, ()> {
    let info = match path.symlink_metadata() {
        Ok(info) => info,
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(_) => return Err(()),
    };
    if !info.is_file() || info.len() > 4096 {
        return Err(());
    }
    let mut bytes = Vec::new();
    let file = fs::File::open(path).map_err(|_| ())?;
    file.take(4097).read_to_end(&mut bytes).map_err(|_| ())?;
    Ok(Some(bytes))
}

fn finished(app: &Path) -> bool {
    let linked = app.symlink_metadata().is_ok_and(|info| !info.is_dir());
    let doc = match small(&app.join(RECEIPT)) {
        Ok(Some(bytes)) if !linked => serde_json::from_slice::<Value>(&bytes).unwrap_or_default(),
        _ => return false,
    };
    doc["schema_version"] == 1
        && doc["complete"] == true
        && matches!(doc["mode"].as_str(), Some("standalone" | "org"))
}

/// This app was a guest here before. It never becomes the owner by itself.
fn noted(places: &Places) -> bool {
    let Some(own) = &places.own else { return false };
    // An unreadable note still says someone wrote one.
    !matches!(small(&own.join(NOTE)), Ok(None))
}
fn note(places: &Places) {
    let Some(own) = places.own.as_ref().filter(|_| !noted(places)) else {
        return;
    };
    let doc = json!({"schema_version":1,"guest_of":APP});
    let _ = fs::create_dir_all(own).and_then(|()| fs::write(own.join(NOTE), doc.to_string()));
}

/// This app set the computer up, or began to. The installed CLI is its own.
fn claimed(places: &Places) -> bool {
    let own = places.own.as_ref();
    own.is_some_and(|own| matches!(small(&own.join(CLAIM)), Ok(Some(_))))
}
/// Written before setup changes anything, so a setup that was cut off is still
/// known as this app's.
pub fn claim() -> std::io::Result<()> {
    if crate::identity::OFFICIAL {
        return Ok(());
    }
    let own = crate::preferences::directory().ok_or(std::io::ErrorKind::NotFound)?;
    fs::create_dir_all(&own)?;
    fs::write(own.join(CLAIM), json!({"schema_version":1}).to_string())
}

#[derive(Clone, Debug, PartialEq)]
struct Identity {
    path: PathBuf,
    size: u64,
    changed: Option<SystemTime>,
    #[cfg(unix)]
    file: (u64, u64),
}
fn identity(path: &Path) -> Option<Identity> {
    let info = path.symlink_metadata().ok()?;
    Some(Identity {
        path: path.to_owned(),
        size: info.len(),
        changed: info.modified().ok(),
        #[cfg(unix)]
        file: {
            use std::os::unix::fs::MetadataExt;
            (info.dev(), info.ino())
        },
    })
}

/// Which stores a CLI opens: the format it writes, and how it reads.
#[derive(Clone, Debug, PartialEq)]
struct Store {
    format: u64,
    contract: String,
}
fn store(doc: &Value) -> Option<Store> {
    let store = &doc["local_store"];
    (doc["schema_version"] == 1).then_some(())?;
    Some(Store {
        format: store["schema"].as_u64().filter(|n| *n > 0)?,
        contract: store["read_contract"]
            .as_str()
            .filter(|c| !c.is_empty())?
            .into(),
    })
}
fn compare(own: Option<Store>, installed: Option<Store>) -> Standing {
    match (own, installed) {
        (Some(own), Some(installed)) if own == installed => Standing::Guest,
        (Some(own), Some(installed)) if installed.format > own.format => Standing::Newer,
        _ => Standing::Outdated,
    }
}

/// What was last decided. One lock holds it whole, so nobody can see a
/// program that belongs to another standing.
struct Decided {
    grant: Option<Grant>,
    compared: Option<(Identity, Identity, Standing)>,
}
static DECIDED: Mutex<Decided> = Mutex::new(Decided {
    grant: None,
    compared: None,
});

/// Which program may touch the local data, and as what.
#[derive(Clone, Debug, PartialEq)]
pub struct Grant {
    pub standing: Standing,
    pub program: PathBuf,
}

/// The one program that may run now. None until the evidence was checked, and
/// in every standing but these two: there is no program to fall back to.
pub fn grant() -> Option<Grant> {
    DECIDED.lock().ok()?.grant.clone()
}
/// The profile could not be checked, or something is under way in it.
pub fn withdraw() {
    if let Ok(mut decided) = DECIDED.lock() {
        decided.grant = None
    }
}

/// Looks at the evidence again. It is cheap enough to ask before every read
/// and change: the programs are only questioned when a file was replaced.
pub fn check(own: &Path, ask: impl Fn(&Path) -> Option<Value>) -> Standing {
    let Ok(mut decided) = DECIDED.lock() else {
        return Standing::Unfinished;
    };
    let Some(places) = Places::here() else {
        decided.grant = None;
        return Standing::Unfinished;
    };
    let standing = judge(&places, own, &mut decided.compared, ask);
    let program = match standing {
        Standing::Owner => Some(own.to_owned()),
        Standing::Guest => Some(places.installed.clone()),
        _ => None,
    };
    decided.grant = program.map(|program| Grant { standing, program });
    if standing == Standing::Guest {
        note(&places);
    }
    standing
}

/// Whether this app may set up and look after this computer. It asks no
/// program and does not look at work under way, which only its owner may end.
pub fn owns() -> bool {
    let Some(places) = Places::here() else {
        return false;
    };
    judge(&places, Path::new(""), &mut None, |_| None) == Standing::Owner
}

fn judge(
    places: &Places,
    own: &Path,
    compared: &mut Option<(Identity, Identity, Standing)>,
    ask: impl Fn(&Path) -> Option<Value>,
) -> Standing {
    // The official app took the place of the one that finished the setup.
    if crate::identity::OFFICIAL {
        return Standing::Owner;
    }
    let exists = |path: &Path| path.symlink_metadata().is_ok();
    let helper = exists(&places.installed) && !claimed(places);
    let used = exists(&places.app) || helper || noted(places);
    if !used {
        return Standing::Owner;
    }
    if places.moved {
        return Standing::Apart;
    }
    // Any marker means an upgrade that has not ended, whatever it says.
    if exists(&places.data.join(UPGRADING)) {
        return Standing::Upgrading;
    }
    if !finished(&places.app) || regular_program(&places.installed).is_err() {
        return Standing::Unfinished;
    }
    let (Some(ours), Some(theirs)) = (identity(own), identity(&places.installed)) else {
        return Standing::Unfinished;
    };
    if let Some((a, b, standing)) = compared
        && (&*a, &*b) == (&ours, &theirs)
    {
        return *standing;
    }
    let answered = std::cell::Cell::new(true);
    let read = |path: &Path| {
        let doc = ask(path);
        answered.set(answered.get() && doc.is_some());
        doc.as_ref().and_then(store)
    };
    let standing = compare(read(own), read(&places.installed));
    // A program that was stopped or slow says nothing. It is asked again.
    if !answered.get() {
        *compared = None;
        return standing;
    }
    // Replaced while it was being asked: ask again next time.
    *compared =
        (identity(&places.installed).as_ref() == Some(&theirs)).then_some((ours, theirs, standing));
    standing
}

/// What only the owner of the setup may run.
pub fn owner_only(argv: &[String]) -> bool {
    owner_only_on(cfg!(windows), argv)
}
pub(super) fn owner_only_on(windows: bool, argv: &[String]) -> bool {
    let word = |i: usize| argv.get(i).map_or("", String::as_str);
    match word(0) {
        "init" | "auth" | "setup" | "relay" | "uninstall" | "admin-finalize" | "lms"
        | "admin-apply" | "export" | "desktop-approval" => true,
        // The services answer these only to the Catalyst app itself.
        "vault" => matches!(word(1), "answer" | "account"),
        "resources" => {
            matches!(word(1), "approve" | "deny")
                // Windows looks at which app started the answering program.
                || windows && matches!(word(1), "config" | "incident")
        }
        _ => false,
    }
}
pub fn refused() -> Failure {
    Failure::new("owner_only", OWNER_ONLY)
}

// The official app is never a guest.
#[cfg(all(test, feature = "official"))]
#[test]
fn the_official_app_goes_on_with_the_setup_that_is_there() {
    let folder = tempfile::tempdir().unwrap();
    let places = Places {
        app: folder.path().to_owned(),
        data: folder.path().to_owned(),
        installed: folder.path().join("openbox"),
        own: Some(folder.path().join("state")),
        moved: false,
    };
    fs::write(folder.path().join(RECEIPT), "{}").unwrap();
    fs::write(&places.installed, "program").unwrap();
    let ask = |_: &Path| panic!("there is no other app to compare with");
    let standing = judge(&places, Path::new(""), &mut None, ask);
    assert_eq!(standing, Standing::Owner);
}

#[cfg(all(test, not(feature = "official")))]
#[path = "guest_tests.rs"]
mod tests;

#[cfg(all(test, unix, not(feature = "official")))]
#[path = "guest_process_tests.rs"]
mod process_tests;
