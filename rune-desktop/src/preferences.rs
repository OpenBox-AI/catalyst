//! UI-only preferences. Keep them in Rune's own app directory, never the
//! shipping desktop's web storage or the CLI's data directory.
use crate::identity::APP_ID;
use serde_json::{Value, json};
use std::{
    fs,
    io::{self, Read, Write},
    path::{Path, PathBuf},
    sync::atomic::{AtomicU64, Ordering},
};

const FILE: &str = "appearance.json";
const MAX_BYTES: u64 = 4096;
const SAVE_ERROR: &str = "Couldn’t save appearance and sidebar preferences.";

#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct Preferences {
    pub dark: Option<bool>,
    /// The user's choice, independent of the narrow-window rail.
    pub rail: bool,
    pub hide_suggestions: bool,
    /// Team suggestions dismissed for good.
    pub dismissed: Vec<String>,
    pub pins: Vec<String>,
    /// The tour of a chat was finished before.
    pub toured: bool,
}

pub(crate) fn directory() -> Option<PathBuf> {
    #[cfg(not(test))]
    {
        let dir = rune::dirs::AppDirs::new(APP_ID)?;
        Some(dir.config().to_owned()).filter(|path| path.is_absolute())
    }
    #[cfg(test)]
    {
        // Only a test process with a home of its own names a folder.
        std::env::var_os("RUNE_TEST_STATE").map(PathBuf::from)
    }
}

fn ordinary(path: &Path, dir: bool) -> io::Result<bool> {
    let metadata = match path.symlink_metadata() {
        Ok(info) => info,
        Err(e) if e.kind() == io::ErrorKind::NotFound => return Ok(false),
        Err(e) => return Err(e),
    };
    #[cfg(windows)]
    {
        use std::os::windows::fs::MetadataExt;
        if metadata.file_attributes() & 0x400 != 0 {
            return Err(io::ErrorKind::InvalidInput.into());
        }
    }
    if (dir && metadata.is_dir()) || (!dir && metadata.is_file()) {
        Ok(true)
    } else {
        Err(io::ErrorKind::InvalidInput.into())
    }
}

impl Preferences {
    pub fn load() -> Self {
        directory().as_deref().map(Self::read).unwrap_or_default()
    }

    pub fn save(&self) -> Result<(), String> {
        self.write(&directory().ok_or(SAVE_ERROR)?)
            .map_err(|_| SAVE_ERROR.to_owned())
    }

    fn read(dir: &Path) -> Self {
        let path = dir.join(FILE);
        if ordinary(dir, true).ok() != Some(true) || ordinary(&path, false).ok() != Some(true) {
            return Self::default();
        }
        let mut bytes = Vec::new();
        let Ok(mut file) = fs::File::open(path).map(|f| f.take(MAX_BYTES + 1)) else {
            return Self::default();
        };
        if file.read_to_end(&mut bytes).is_err() || bytes.len() as u64 > MAX_BYTES {
            return Self::default();
        }
        let Ok(value) = serde_json::from_slice::<Value>(&bytes) else {
            return Self::default();
        };
        Self {
            dark: match value["openbox.theme"].as_str() {
                Some("dark") => Some(true),
                Some("light") => Some(false),
                _ => None,
            },
            hide_suggestions: value["openbox.team-suggestions"]["hidden"] == true,
            dismissed: value["openbox.team-suggestions"]["dismissed"]
                .as_array()
                .into_iter()
                .flatten()
                .filter_map(Value::as_str)
                .filter(|id| crate::team_tip::valid(id))
                .map(str::to_owned)
                .collect(),
            pins: value["catalyst.features.pins"]
                .as_array()
                .into_iter()
                .flatten()
                .filter_map(Value::as_str)
                .filter(|id| crate::help::valid_pin(id))
                .fold(Vec::new(), |mut pins, id| {
                    if !pins.iter().any(|v| v == id) {
                        pins.push(id.to_owned())
                    }
                    pins
                }),
            rail: value["catalyst.sidebar.rail"] == "1",
            toured: value["catalyst.tours.session"] == "done",
        }
    }

    fn write(&self, dir: &Path) -> io::Result<()> {
        static NEXT: AtomicU64 = AtomicU64::new(0);
        if !ordinary(dir, true)? {
            fs::create_dir_all(dir)?;
        }
        let path = dir.join(FILE);
        ordinary(&path, false)?;
        let mut value = json!({"catalyst.sidebar.rail":if self.rail{"1"}else{"0"}});
        value["catalyst.features.pins"] = json!(self.pins);
        value["openbox.team-suggestions"] =
            json!({"hidden":self.hide_suggestions,"dismissed":self.dismissed});
        if self.toured {
            value["catalyst.tours.session"] = json!("done");
        }
        if let Some(dark) = self.dark {
            value["openbox.theme"] = json!(if dark { "dark" } else { "light" });
        }
        let temp = dir.join(format!(
            ".{FILE}.{}.{}.tmp",
            std::process::id(),
            NEXT.fetch_add(1, Ordering::Relaxed)
        ));
        let mut file = fs::File::create_new(&temp)?;
        let result = (|| {
            file.write_all(value.to_string().as_bytes())?;
            file.sync_all()?;
            drop(file);
            fs::rename(&temp, path)
        })();
        if result.is_err() {
            let _ = fs::remove_file(temp);
        }
        result
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::atomic::{AtomicUsize, Ordering};

    struct Scratch(PathBuf);

    impl Scratch {
        fn new() -> Self {
            static NEXT: AtomicUsize = AtomicUsize::new(0);
            let root = std::env::temp_dir().join(format!(
                "rune-prefs-{}-{}",
                std::process::id(),
                NEXT.fetch_add(1, Ordering::Relaxed)
            ));
            fs::create_dir(&root).unwrap();
            Self(root)
        }
    }

    impl Drop for Scratch {
        fn drop(&mut self) {
            fs::remove_dir_all(&self.0).unwrap()
        }
    }

    #[test]
    fn defaults_and_corruption_do_not_write_on_load() {
        let scratch = Scratch::new();
        let dir = scratch.0.join(APP_ID);
        assert_eq!(Preferences::read(&dir), Preferences::default());
        assert!(!dir.exists());
        fs::create_dir(&dir).unwrap();
        for data in [b"{".to_vec(), vec![b' '; MAX_BYTES as usize + 1]] {
            fs::write(dir.join(FILE), &data).unwrap();
            assert_eq!(Preferences::read(&dir), Preferences::default());
            assert_eq!(fs::read(dir.join(FILE)).unwrap(), data);
        }
    }

    #[test]
    fn explicit_theme_and_rail_round_trip_independently() {
        let scratch = Scratch::new();
        let dir = scratch.0.join(APP_ID);
        for dark in [Some(false), Some(true), None] {
            for rail in [false, true] {
                let p = Preferences {
                    dark,
                    rail,
                    ..Default::default()
                };
                p.write(&dir).unwrap();
                assert_eq!(Preferences::read(&dir), p);
                let value: Value =
                    serde_json::from_slice(&fs::read(dir.join(FILE)).unwrap()).unwrap();
                assert_eq!(value.get("openbox.theme").is_some(), dark.is_some());
                assert_eq!(fs::read_dir(&dir).unwrap().count(), 1);
            }
        }
        fs::write(
            dir.join(FILE),
            br#"{"openbox.theme":"unknown","catalyst.sidebar.rail":"1"}"#,
        )
        .unwrap();
        assert_eq!(
            Preferences::read(&dir),
            Preferences {
                dark: None,
                rail: true,
                ..Default::default()
            }
        );
        fs::write(
            dir.join(FILE),
            br#"{"openbox.theme":"dark","catalyst.sidebar.rail":true}"#,
        )
        .unwrap();
        assert_eq!(
            Preferences::read(&dir),
            Preferences {
                dark: Some(true),
                rail: false,
                ..Default::default()
            }
        );
    }

    #[cfg(unix)]
    #[test]
    fn refuse_linked_profile_or_file() {
        use std::os::unix::fs::symlink;
        let scratch = Scratch::new();
        let other = scratch.0.join("another-app");
        let dir = scratch.0.join(APP_ID);
        fs::create_dir(&other).unwrap();
        let old = br#"{"openbox.theme":"dark"}"#;
        fs::write(other.join(FILE), old).unwrap();
        symlink(&other, &dir).unwrap();
        assert_eq!(Preferences::read(&dir), Preferences::default());
        assert!(Preferences::default().write(&dir).is_err());
        fs::remove_file(&dir).unwrap();
        fs::create_dir(&dir).unwrap();
        symlink(other.join(FILE), dir.join(FILE)).unwrap();
        assert_eq!(Preferences::read(&dir), Preferences::default());
        assert!(Preferences::default().write(&dir).is_err());
        assert_eq!(fs::read(other.join(FILE)).unwrap(), old);
    }
}

#[cfg(test)]
#[test]
fn team_suggestions_default_on_and_round_trip() {
    let prefs = Preferences::default();
    assert!(!prefs.hide_suggestions);
    let off = Preferences {
        hide_suggestions: true,
        dismissed: vec!["spend".into(), "vault".into()],
        ..prefs
    };
    let temp = std::env::temp_dir().join(format!("catalyst-team-pref-{}", std::process::id()));
    std::fs::create_dir(&temp).unwrap();
    off.write(&temp).unwrap();
    assert_eq!(Preferences::read(&temp), off);
    std::fs::remove_file(temp.join(FILE)).unwrap();
    std::fs::remove_dir(temp).unwrap();
}

#[cfg(test)]
#[test]
fn feature_pins_and_the_finished_tour_survive_a_restart() {
    let dir = std::env::temp_dir().join(format!("catalyst-feature-pins-{}", std::process::id()));
    fs::create_dir(&dir).unwrap();
    let prefs = Preferences {
        pins: vec!["F03".into(), "F01".into()],
        toured: true,
        ..Default::default()
    };
    prefs.write(&dir).unwrap();
    assert_eq!(Preferences::read(&dir), prefs);
    fs::remove_file(dir.join(FILE)).unwrap();
    fs::remove_dir(dir).unwrap();
}
