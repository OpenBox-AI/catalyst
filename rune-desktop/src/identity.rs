//! Which app this is. The official build is Catalyst itself: it has the name,
//! the identifier and the folders the app always had, so an update from an
//! earlier release goes on with the setup that is there. Every other build is
//! a development app beside Catalyst and keeps to a folder of its own.
use serde_json::{Map, Value};

pub const OFFICIAL: bool = cfg!(feature = "official");

/// The identifier of the Catalyst app.
pub const CATALYST: &str = "ai.openbox.desktop";
/// As the package names the app. The system files notifications under it.
pub const BUNDLE_ID: &str = if OFFICIAL {
    CATALYST
} else {
    "ai.openbox.rune.dev"
};
/// The folder the app keeps its own state in, and its lock.
pub const APP_ID: &str = if OFFICIAL {
    CATALYST
} else {
    "ai.openbox.catalyst.rune"
};
/// The release this is, as the build was told.
pub const VERSION: &str = env!("CATALYST_VERSION");

/// Where releases, usage reports and feedback go. build.rs takes it from the
/// shipping app's own configuration, and only for an official build.
pub fn plugins() -> Map<String, Value> {
    #[cfg(feature = "official")]
    std::hint::black_box(&BUNDLE_TYPE);
    serde_json::from_str(env!("CATALYST_PLUGINS")).unwrap_or_default()
}

/// `tauri bundle` packages the official app and marks a Windows installation
/// here, in place of UNK.
#[cfg(feature = "official")]
#[used]
static BUNDLE_TYPE: [u8; 27] = *b"__TAURI_BUNDLE_TYPE_VAR_UNK";

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_the_official_build_is_catalyst_and_updates_itself() {
        assert_eq!(BUNDLE_ID == CATALYST, OFFICIAL);
        assert_eq!(APP_ID == CATALYST, OFFICIAL);
        assert_eq!(plugins().contains_key("updater"), OFFICIAL);
        assert!(rune_owner::Version::parse(VERSION).is_ok());
    }
}
