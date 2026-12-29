use std::env;
use std::path::Path;

/// The bundled CLI (and, on macOS, the native approval helpers) is compiled from the Go module by `npm run sidecar`
/// (run by `tauri dev` and by the bundle step). Plain `cargo check` and
/// `cargo test` do not need it, so when it is absent and nothing asked for a
/// strict check, drop it from this compile's config with a warning instead of
/// failing. The `tauri` npm script sets OPENBOX_REQUIRE_SIDECAR=1, and the
/// Tauri bundler reads the config on its own, so a shipped app still fails
/// without the CLI.
fn main() {
    println!("cargo:rerun-if-env-changed=OPENBOX_REQUIRE_SIDECAR");
    println!("cargo:rerun-if-env-changed=OPENBOX_TEAM_ID");
    let triple = env::var("TARGET").expect("cargo sets TARGET for build scripts");
    require_team_for_release(&triple);
    let ext = if triple.contains("windows") {
        ".exe"
    } else {
        ""
    };
    let sidecar = format!("binaries/openbox-{triple}{ext}");
    println!("cargo:rerun-if-changed={sidecar}");

    let lane = format!("binaries/openbox-lane-{triple}.exe");
    if triple.contains("windows") {
        println!("cargo:rerun-if-changed={lane}");
    }

    // The native resources are built before strict macOS bundle builds. Only a
    // macOS build watches them: Cargo treats a watched file that does not exist
    // as changed, so elsewhere every cargo call would compile the app again.
    let helper = "resources/openbox-confirm";
    let dialog = "resources/OpenBox Approval.app/Contents/MacOS/openbox-approval";
    let vault = "resources/openbox-vault";
    if triple.contains("apple-darwin") {
        for resource in [helper, dialog, vault] {
            println!("cargo:rerun-if-changed={resource}");
        }
    }

    let strict = env::var("OPENBOX_REQUIRE_SIDECAR").is_ok_and(|v| v == "1");
    let mut merged: serde_json::Value = env::var("TAURI_CONFIG")
        .ok()
        .and_then(|s| serde_json::from_str(&s).ok())
        .unwrap_or_else(|| serde_json::json!({}));
    let mut relaxed = false;
    if !strict && !Path::new("resources/jev-bundle").exists() {
        merged["bundle"]["resources"]["resources/jev-bundle"] = serde_json::Value::Null;
        relaxed = true;
    }
    if !strict && !Path::new("resources/licenses").exists() {
        merged["bundle"]["resources"]["resources/licenses"] = serde_json::Value::Null;
        relaxed = true;
    }
    if !strict
        && (!Path::new(&sidecar).exists()
            || (triple.contains("windows") && !Path::new(&lane).exists()))
    {
        println!("cargo:warning={sidecar} is missing; compiling without the bundled CLI (run `npm run sidecar`)");
        merged["bundle"]["externalBin"] = serde_json::Value::Null;
        relaxed = true;
    }
    if !strict
        && triple.contains("apple-darwin")
        && (!Path::new(helper).exists() || !Path::new(dialog).exists() || !Path::new(vault).exists())
    {
        println!("cargo:warning=Desktop helpers are missing; compiling without bundled helpers (run `npm run sidecar`)");
        merged["bundle"]["resources"] = serde_json::Value::Null;
        relaxed = true;
    }
    if relaxed {
        // SAFETY: the build script is single-threaded at this point.
        unsafe { env::set_var("TAURI_CONFIG", merged.to_string()) };
    }

    tauri_build::build()
}

/// A macOS release build verifies the bundled CLI against `OPENBOX_TEAM_ID` before
/// running it as an administrator (`src/admin.rs`) and refuses without one.
/// Such an app could install but never finish its system proxy step or its
/// uninstall, so a release build without a valid team ID is not produced at
/// all. Development uses `npm run tauri build -- --debug`, which skips the
/// signature check by design.
fn require_team_for_release(target: &str) {
    if !target.ends_with("-apple-darwin") || env::var("PROFILE").as_deref() != Ok("release") {
        return;
    }
    let team = env::var("OPENBOX_TEAM_ID").unwrap_or_default();
    let valid = team.len() == 10
        && team
            .bytes()
            .all(|b| b.is_ascii_uppercase() || b.is_ascii_digit());
    if !valid {
        panic!(
            "a release build of the OpenBox app needs OPENBOX_TEAM_ID (the 10-character Apple team ID that signs \
             the app and its bundled CLI); without it the administrator step and uninstall cannot finish. \
             For a local build use `npm run tauri build -- --debug`."
        );
    }
}
