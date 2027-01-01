use super::*;
use std::cell::Cell;

struct Computer {
    folder: tempfile::TempDir,
    own: PathBuf,
    places: Places,
}
impl Computer {
    /// A computer where the Catalyst app finished its setup.
    fn new() -> Self {
        let folder = tempfile::tempdir().unwrap();
        let at = |name: &str| folder.path().join(name);
        for dir in ["app", "data", "bin", "rune"] {
            fs::create_dir(at(dir)).unwrap();
        }
        let places = Places {
            app: at("app"),
            data: at("data"),
            installed: at("bin/openbox"),
            own: Some(at("state")),
            moved: false,
        };
        let own = at("rune/openbox");
        for path in [&places.installed, &own] {
            fs::write(path, "program").unwrap();
            #[cfg(unix)]
            {
                use std::os::unix::fs::PermissionsExt;
                fs::set_permissions(path, fs::Permissions::from_mode(0o755)).unwrap();
            }
        }
        let computer = Self {
            own,
            places,
            folder,
        };
        computer.receipt(r#"{"schema_version":1,"complete":true,"mode":"standalone"}"#);
        computer
    }
    fn receipt(&self, words: &str) {
        fs::write(self.places.app.join(RECEIPT), words).unwrap();
    }
    fn judge(&self) -> Standing {
        self.with(|_| Some(version(21, "a")))
    }
    fn with(&self, ask: impl Fn(&Path) -> Option<Value>) -> Standing {
        judge(&self.places, &self.own, &mut None, ask)
    }
}
fn version(format: u64, contract: &str) -> Value {
    json!({"schema_version":1,"version":"0.3.0",
        "local_store":{"schema":format,"oldest":1,"read_contract":contract}})
}

#[test]
fn a_finished_setup_of_the_catalyst_app_makes_this_one_a_guest() {
    let computer = Computer::new();
    assert_eq!(computer.judge(), Standing::Guest);
    computer.receipt(r#"{"schema_version":1,"complete":true,"mode":"org"}"#);
    assert_eq!(computer.judge(), Standing::Guest);
}

#[test]
fn a_receipt_that_does_not_say_finished_is_no_evidence() {
    let computer = Computer::new();
    for words in [
        "",
        "null",
        r#"{"schema_version":2,"complete":true,"mode":"org"}"#,
        r#"{"schema_version":1,"complete":false,"mode":"org"}"#,
        r#"{"schema_version":1,"complete":"true","mode":"org"}"#,
        r#"{"schema_version":1,"complete":true,"mode":"guest"}"#,
        &format!(
            r#"{{"schema_version":1,"complete":true,"mode":"org"}}{}"#,
            " ".repeat(4096)
        ),
    ] {
        computer.receipt(words);
        assert_eq!(computer.judge(), Standing::Unfinished, "{words:.60}");
    }
    #[cfg(unix)]
    {
        let real = computer.folder.path().join("real");
        fs::write(
            &real,
            r#"{"schema_version":1,"complete":true,"mode":"org"}"#,
        )
        .unwrap();
        let receipt = computer.places.app.join(RECEIPT);
        fs::remove_file(&receipt).unwrap();
        std::os::unix::fs::symlink(&real, &receipt).unwrap();
        assert_eq!(computer.judge(), Standing::Unfinished);
    }
}

#[test]
fn only_a_computer_without_the_catalyst_app_may_be_set_up_here() {
    let mut computer = Computer::new();
    let (app, installed) = (
        computer.places.app.clone(),
        computer.places.installed.clone(),
    );
    // Its helper alone, or its folder alone, still means it was here.
    fs::remove_dir_all(&app).unwrap();
    assert_eq!(computer.judge(), Standing::Unfinished);
    fs::remove_file(&installed).unwrap();
    assert_eq!(computer.judge(), Standing::Owner);
    fs::create_dir(&app).unwrap();
    assert_eq!(computer.judge(), Standing::Unfinished);
    fs::remove_dir(&app).unwrap();
    // A guest whose host was removed does not take over the computer.
    note(&computer.places);
    assert!(noted(&computer.places));
    assert_eq!(computer.judge(), Standing::Unfinished);
    computer.places.own = None;
    assert_eq!(computer.judge(), Standing::Owner);
}

#[test]
fn the_catalyst_app_finishes_its_upgrade_first() {
    let computer = Computer::new();
    let marker = computer.places.data.join(UPGRADING);
    for words in ["1", "", "{}"] {
        fs::write(&marker, words).unwrap();
        assert_eq!(computer.judge(), Standing::Upgrading);
    }
    fs::remove_file(&marker).unwrap();
    assert_eq!(computer.judge(), Standing::Guest);
}

#[test]
fn another_data_folder_is_not_taken_for_the_real_one() {
    let mut computer = Computer::new();
    computer.places.moved = true;
    assert_eq!(computer.judge(), Standing::Apart);
}

#[test]
fn both_programs_must_keep_the_same_kind_of_store() {
    let computer = Computer::new();
    let installed = computer.places.installed.clone();
    let mixed = |theirs: Option<Value>| {
        computer.with(|path| {
            if path == installed {
                theirs.clone()
            } else {
                Some(version(21, "a"))
            }
        })
    };
    assert_eq!(mixed(Some(version(21, "a"))), Standing::Guest);
    assert_eq!(mixed(Some(version(22, "a"))), Standing::Newer);
    for older in [
        Some(version(20, "a")),
        Some(version(21, "b")),
        Some(json!({"schema_version":1,"version":"0.1.0"})),
        Some(json!({"schema_version":2,"local_store":{"schema":21,"read_contract":"a"}})),
        None,
    ] {
        assert_eq!(mixed(older), Standing::Outdated);
    }
}

#[test]
fn the_programs_are_asked_again_only_after_one_was_replaced() {
    let computer = Computer::new();
    let asked = Cell::new(0);
    let mut compared = None;
    let mut look = || {
        judge(&computer.places, &computer.own, &mut compared, |_| {
            asked.set(asked.get() + 1);
            Some(version(21, "a"))
        })
    };
    assert_eq!((look(), asked.get()), (Standing::Guest, 2));
    assert_eq!((look(), asked.get()), (Standing::Guest, 2));
    fs::write(&computer.places.installed, "a newer program").unwrap();
    assert_eq!((look(), asked.get()), (Standing::Guest, 4));
    #[cfg(unix)]
    {
        // Anyone could replace a program that others may write.
        use std::os::unix::fs::PermissionsExt;
        let open = fs::Permissions::from_mode(0o777);
        fs::set_permissions(&computer.places.installed, open).unwrap();
        assert_eq!(look(), Standing::Unfinished);
    }
}

#[test]
fn a_program_that_did_not_answer_is_asked_again() {
    let computer = Computer::new();
    let mut compared = None;
    let mut look = |answer: Option<Value>| {
        judge(&computer.places, &computer.own, &mut compared, |_| {
            answer.clone()
        })
    };
    // It was stopped, or too slow. That is no verdict about its version.
    assert_ne!(look(None), Standing::Guest);
    assert_eq!(look(Some(version(21, "a"))), Standing::Guest);
}

#[test]
fn a_guest_keeps_ordinary_work_and_loses_what_belongs_to_the_owner() {
    let words = |s: &str| -> Vec<String> { s.split(' ').map(str::to_owned).collect() };
    for refused in [
        "init --provider codex",
        "auth openbox",
        "setup begin",
        "setup managed-engine",
        "relay enable",
        "uninstall",
        "admin-finalize",
        "lms migrate",
        "vault answer 0123456789ab --deny",
        "vault account save",
        "vault account remove aws",
        "resources approve R-1",
        "resources deny R-1",
    ] {
        assert!(owner_only(&words(refused)), "{refused}");
    }
    for kept in [
        "session answer Q-1 continue",
        "session goal set",
        "rules set",
        "safety preset recommended",
        "config set",
        "restore abcdef12",
        "storage config --total-gib 5",
        "resources stop srv:48211",
        "resources config --runaway-stop=true",
        "vault revoke g0123456789ab",
        "finops mutate",
        "checks wrong",
    ] {
        assert!(!owner_only_on(false, &words(kept)), "{kept}");
    }
    // Windows takes the developer's word about stopped commands only from the
    // Catalyst app's own program.
    for refused in [
        "resources config --runaway-stop=false",
        "resources incident ra07 allow",
    ] {
        assert!(owner_only_on(true, &words(refused)), "{refused}");
        assert!(!owner_only_on(false, &words(refused)), "{refused}");
    }
    assert!(!owner_only_on(true, &words("resources status")));
}

#[test]
fn a_setup_this_app_began_stays_its_own() {
    let computer = Computer::new();
    fs::remove_dir_all(&computer.places.app).unwrap();
    assert_eq!(computer.judge(), Standing::Unfinished);
    let own = computer.places.own.as_ref().unwrap();
    fs::create_dir_all(own).unwrap();
    fs::write(own.join(CLAIM), "{}").unwrap();
    assert_eq!(computer.judge(), Standing::Owner);
    // The Catalyst app came later. It has to finish first, then it is the owner.
    fs::create_dir(&computer.places.app).unwrap();
    assert_eq!(computer.judge(), Standing::Unfinished);
    computer.receipt(r#"{"schema_version":1,"complete":true,"mode":"org"}"#);
    assert_eq!(computer.judge(), Standing::Guest);
}
