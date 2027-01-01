//! `update.rs` keeps its child modules in a folder of its own name, which a
//! `#[path]` reference cannot follow. They are read from the shipping source
//! and laid out side by side for this build only.
use std::{env, fs, path::PathBuf};

fn main() {
    let source = PathBuf::from(env::var_os("CARGO_MANIFEST_DIR").unwrap())
        .join("../../desktop/src-tauri/src");
    let out = PathBuf::from(env::var_os("OUT_DIR").unwrap());
    for (from, to) in [
        ("update.rs", "update.rs"),
        ("update/installer.rs", "installer.rs"),
        ("update/releases.rs", "releases.rs"),
    ] {
        let from = source.join(from);
        println!("cargo:rerun-if-changed={}", from.display());
        fs::copy(&from, out.join(to)).unwrap();
    }
    let path = out.join("update.rs");
    let module = format!("#[allow(dead_code)]\n#[path = {path:?}]\nmod update;\n");
    fs::write(out.join("shared.rs"), module).unwrap();
}
