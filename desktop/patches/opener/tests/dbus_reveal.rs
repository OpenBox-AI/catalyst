// SPDX-License-Identifier: Apache-2.0
#![cfg(target_os = "linux")]

use std::{path::Path, sync::mpsc};
use tauri_plugin_opener::reveal_items_in_dir;

struct FileManager(mpsc::Sender<(Vec<String>, String)>);

#[zbus::interface(name = "org.freedesktop.FileManager1")]
impl FileManager {
    fn show_items(&self, uris: Vec<String>, startup_id: String) {
        self.0.send((uris, startup_id)).unwrap();
    }
}

#[test]
#[ignore = "requires a private dbus-run-session"]
fn reveal_from_async_command_sends_all_file_uris() {
    let (tx, rx) = mpsc::channel();
    let _manager = tauri::async_runtime::block_on(
        zbus::connection::Builder::session()
            .name("org.freedesktop.FileManager1")
            .replace_existing_names(false)
            .serve_at("/org/freedesktop/FileManager1", FileManager(tx))
            .build(),
    )
    .unwrap();

    let files = ["Cargo.toml", "src/lib.rs"];
    let expected = files.map(|file| {
        let path = Path::new(file).canonicalize().unwrap();
        url::Url::from_file_path(path).unwrap().to_string()
    });
    tauri::async_runtime::block_on(async { reveal_items_in_dir(files) }).unwrap();
    let (uris, startup_id) = rx.try_recv().unwrap();
    assert_eq!(uris, expected);
    assert!(startup_id.is_empty());
}
