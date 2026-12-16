//! Native, opt-in check driven by verify-package-upgrade.py using final artifacts.
use super::*;

fn package(root: &Path, home: &Path) -> Paths {
    Paths {
        home: home.to_owned(),
        bundled_cli: root.join(CLI_NAME),
        bundled_confirm: cfg!(target_os = "macos").then(|| root.join(CONFIRM_NAME)),
        bundled_lane: cfg!(windows).then(|| root.join(LANE_NAME)),
    }
}

fn binaries(paths: &Paths) -> impl Iterator<Item = &PathBuf> {
    std::iter::once(&paths.bundled_cli)
        .chain(paths.bundled_confirm.iter())
        .chain(paths.bundled_lane.iter())
}

fn assert_installed(paths: &Paths) {
    for src in binaries(paths) {
        let installed = stable_dir(&paths.home).join(src.file_name().unwrap());
        assert!(
            same_binary(src, &installed).unwrap(),
            "mismatched {installed:?}"
        );
    }
}

#[test]
#[ignore = "requires native packages staged by verify-package-upgrade.py"]
fn final_archives() {
    let root = PathBuf::from(std::env::var_os("OPENBOX_UPGRADE_INPUT").unwrap());
    // Dedicated process running this exact test. Every version probe inherits an
    // isolated home. Cargo itself can continue using the developer's toolchain.
    let home = tempfile::tempdir().unwrap();
    std::env::set_var("HOME", home.path());
    std::env::set_var("USERPROFILE", home.path());
    std::env::set_var("OPENBOX_HOME", home.path().join(".openbox"));
    let candidate = package(&root.join("candidate"), home.path());
    let baseline = package(&root.join("baseline"), home.path());
    let stable = stable_dir(home.path());
    fs::create_dir_all(&stable).unwrap();
    for src in binaries(&baseline) {
        fs::copy(src, stable.join(src.file_name().unwrap())).unwrap();
    }
    assert_installed(&baseline);
    let installed = root.join("installed");
    let from_cli = installed.is_file();
    if from_cli {
        fs::copy(installed, stable.join(CLI_NAME)).unwrap();
    }

    check_setup_install(&candidate).expect("packaged candidate refused during setup");
    let report = ensure(&candidate, &probe_version, false).unwrap();
    assert_ne!(report.decision, Decision::InstalledNewer);
    assert_installed(&candidate);
    assert_provider_runtime_compatible(&candidate).unwrap();
    if !from_cli {
        let previous = Version::parse(&report.installed_version.unwrap()).unwrap();
        let incoming = Version::parse(&report.bundled_version).unwrap();
        assert!(
            incoming.cmp_precedence(&previous).is_gt(),
            "candidate {incoming} must sort after shipped baseline {previous}"
        );
        let message =
            check_setup_install(&baseline).expect_err("reverse setup accepted a downgrade");
        assert!(message.contains("installed CLI is newer"), "{message}");
        let refused = ensure(&baseline, &probe_version, false).unwrap();
        assert_eq!(refused.decision, Decision::InstalledNewer);
        assert!(!refused.replaced);
        assert_installed(&candidate);
    }
    // cargo test exits successfully if a filter accidentally selects zero tests.
    fs::write(root.join("passed"), b"ok").unwrap();
}
