//! Catalyst's own releases: read from the update feed, fetched, checked and,
//! on a Mac, put in place. The feed only names a release. What is installed
//! has to be signed with the key this app was built with, for exactly the
//! version the feed announced, so neither the feed nor the download can pass
//! off another file or an older release.
use base64::{Engine, engine::general_purpose::STANDARD};
use minisign_verify::{PublicKey, Signature};
use rune_owner::{Updates, Url};
use serde_json::Value;
use std::{future::Future, sync::Mutex, time::Duration};

type Result<T> = std::result::Result<T, String>;

/// The largest release that is fetched. They hold about 100 MB today.
const LARGEST: usize = 1 << 30;
const PLATFORM: &str = if cfg!(target_os = "macos") {
    if cfg!(target_arch = "aarch64") {
        "darwin-aarch64"
    } else {
        "darwin-x86_64"
    }
} else if cfg!(target_arch = "aarch64") {
    "windows-aarch64"
} else {
    "windows-x86_64"
};

#[derive(Clone, Debug, PartialEq)]
struct Release {
    version: String,
    url: String,
    signature: String,
}

/// The releases the shipping configuration points to.
pub struct Releases {
    key: String,
    offered: Mutex<Option<Release>>,
}

impl Releases {
    /// `updater` is that section of the app's configuration. None without a
    /// key that can be read: then nothing could be verified.
    pub fn new(updater: &Value) -> Option<Self> {
        let key = updater["pubkey"].as_str()?.to_owned();
        public_key(&key).ok()?;
        Some(Self {
            key,
            offered: Mutex::default(),
        })
    }
    fn offered(&self) -> Result<Release> {
        let offered = self.offered.lock().unwrap_or_else(|e| e.into_inner());
        offered
            .clone()
            .ok_or_else(|| "no release is on offer".into())
    }
}

fn decoded(value: &str) -> Result<String> {
    let bytes = STANDARD.decode(value.trim()).map_err(|e| e.to_string())?;
    String::from_utf8(bytes).map_err(|e| e.to_string())
}
fn public_key(key: &str) -> Result<PublicKey> {
    PublicKey::decode(&decoded(key)?).map_err(|e| e.to_string())
}

/// Whether these bytes were signed with the key, for this version.
fn check(key: &str, release: &Release, bytes: &[u8]) -> Result<()> {
    let signature = Signature::decode(&decoded(&release.signature)?).map_err(|e| e.to_string())?;
    public_key(key)?
        .verify(bytes, &signature, false)
        .map_err(|e| e.to_string())?;
    // The comment is covered by the signature that was just checked.
    let mut fields = signature.trusted_comment().split('\t');
    let signed = fields.find_map(|field| field.strip_prefix("version:"));
    if signed == Some(release.version.as_str()) {
        Ok(())
    } else {
        Err(format!(
            "signed for version {}, not {}",
            signed.unwrap_or("(none)"),
            release.version
        ))
    }
}

/// A plain connection is only for a test on this computer.
fn allowed(url: &str) -> Result<Url> {
    let url = Url::parse(url).map_err(|e| e.to_string())?;
    let local = matches!(url.host_str(), Some("127.0.0.1" | "localhost"));
    if url.scheme() == "https" || cfg!(debug_assertions) && local {
        Ok(url)
    } else {
        Err("updates are only read over https".into())
    }
}

/// The release a feed names for this platform. None when it has none for it.
fn named(feed: &Value) -> Option<Release> {
    let platform = &feed["platforms"][PLATFORM];
    let word = |value: &Value| value.as_str().map(str::to_owned);
    Some(Release {
        version: word(&feed["version"])?,
        url: word(&platform["url"])?,
        signature: word(&platform["signature"])?,
    })
}

/// Runs one request to its end on the thread that asked for it.
fn wait<T>(work: impl Future<Output = Result<T>>) -> Result<T> {
    tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .map_err(|e| e.to_string())?
        .block_on(work)
}

async fn get(url: Url) -> Result<reqwest::Response> {
    // Somebody else may have chosen the same provider already.
    let _ = rustls::crypto::ring::default_provider().install_default();
    let reply = reqwest::Client::builder()
        .user_agent("Catalyst-Update")
        // Neither may a redirect lead to a plain connection.
        .https_only(url.scheme() == "https")
        .connect_timeout(Duration::from_secs(30))
        .read_timeout(Duration::from_secs(60))
        .build()
        .map_err(|e| e.to_string())?
        .get(url)
        .send()
        .await
        .map_err(|e| e.to_string())?;
    reply.error_for_status().map_err(|e| e.to_string())
}

impl Updates for Releases {
    fn latest(&self, feeds: Vec<String>) -> Result<Option<String>> {
        let mut why = None;
        for feed in feeds {
            let url = allowed(&feed)?;
            let read = async {
                get(url)
                    .await?
                    .json::<Value>()
                    .await
                    .map_err(|e| e.to_string())
            };
            match wait(read) {
                Ok(doc) => {
                    let release = named(&doc);
                    let version = release.as_ref().map(|release| release.version.clone());
                    *self.offered.lock().unwrap_or_else(|e| e.into_inner()) = release;
                    return Ok(version);
                }
                Err(e) => why = Some(e),
            }
        }
        why.map_or(Ok(None), Err)
    }

    fn download(&self, version: &str, progress: &dyn Fn(usize, Option<u64>)) -> Result<Vec<u8>> {
        let release = self.offered()?;
        if release.version != version {
            return Err("another release is on offer".into());
        }
        let url = allowed(&release.url)?;
        let bytes = wait(async {
            let mut reply = get(url).await?;
            let total = reply.content_length();
            let mut bytes = Vec::new();
            while let Some(part) = reply.chunk().await.map_err(|e| e.to_string())? {
                if bytes.len() + part.len() > LARGEST {
                    return Err("the release is too large".to_owned());
                }
                bytes.extend_from_slice(&part);
                progress(part.len(), total);
            }
            Ok(bytes)
        })?;
        check(&self.key, &release, &bytes)?;
        Ok(bytes)
    }

    fn verify(&self, bytes: &[u8]) -> Result<()> {
        check(&self.key, &self.offered()?, bytes)
    }

    /// Windows never comes here: the shared source starts the installer.
    fn install(&self, bytes: &[u8]) -> Result<()> {
        self.verify(bytes)?;
        #[cfg(target_os = "macos")]
        return bundle::replace(&bundle::running()?, bytes);
        #[cfg(not(target_os = "macos"))]
        Err("an installer replaces the app here".into())
    }
}

/// Replacing the app on a Mac: the new one is unpacked beside it on the same
/// volume, and then both change places in one step.
#[cfg(target_os = "macos")]
mod bundle {
    use super::Result;
    use std::{
        ffi::CString,
        fs, io,
        os::unix::{
            ffi::OsStrExt,
            fs::{MetadataExt, PermissionsExt},
        },
        path::{Component, Path, PathBuf},
    };

    /// The bundle this program runs from.
    pub fn running() -> Result<PathBuf> {
        let program = std::env::current_exe().map_err(|e| e.to_string())?;
        around(&program).ok_or_else(|| "this program is not in an app".into())
    }
    fn around(program: &Path) -> Option<PathBuf> {
        let bundle = program.ancestors().nth(3)?;
        (program.parent()?.ends_with("Contents/MacOS") && bundle.extension()? == "app")
            .then(|| bundle.to_owned())
    }

    fn unpack(bytes: &[u8], into: &Path) -> io::Result<()> {
        let mut archive = tar::Archive::new(flate2::read::GzDecoder::new(bytes));
        for entry in archive.entries()? {
            let mut entry = entry?;
            // Everything is inside the one app the archive holds.
            let path: PathBuf = entry.path()?.iter().skip(1).collect();
            let inside = path.components().all(|c| matches!(c, Component::Normal(_)));
            if !inside {
                return Err(io::Error::other("the release leaves its own folder"));
            }
            let path = into.join(path);
            if let Some(parent) = path.parent() {
                fs::create_dir_all(parent)?;
            }
            entry.unpack(path)?;
        }
        if !into.join("Contents/Info.plist").is_file() {
            return Err(io::Error::other("the release holds no app"));
        }
        // A temporary folder is private, but every account may open the app.
        fs::set_permissions(into, fs::Permissions::from_mode(0o755))
    }

    fn swap(app: &Path, new: &Path) -> io::Result<()> {
        let name = |path: &Path| CString::new(path.as_os_str().as_bytes());
        let (app, new) = (name(app)?, name(new)?);
        // SAFETY: both names are valid C strings for the whole call.
        match unsafe { libc::renamex_np(app.as_ptr(), new.as_ptr(), libc::RENAME_SWAP) } {
            0 => Ok(()),
            _ => Err(io::Error::last_os_error()),
        }
    }

    /// For a volume that cannot swap: the old app comes back when the new one
    /// cannot take its place.
    fn shift(app: &Path, new: &Path, old: &Path) -> io::Result<()> {
        fs::rename(app, old)?;
        fs::rename(new, app).inspect_err(|_| {
            let _ = fs::rename(old, app);
        })
    }

    /// The same two moves as an administrator, for an app this account may
    /// not replace. The system asks for the password.
    fn as_administrator(app: &Path, new: &Path, old: &Path) -> io::Result<()> {
        const SCRIPT: &str = "on run {app, new, old}\n\
            set {app, new, old} to {quoted form of app, quoted form of new, quoted form of old}\n\
            do shell script \"/bin/mv \" & app & \" \" & old & \" && { /bin/mv \" & new & \" \" & app & \" || \
            { /bin/mv \" & old & \" \" & app & \"; exit 1; }; }\" with administrator privileges\n\
            end run";
        let ended = std::process::Command::new("/usr/bin/osascript")
            .args(["-e", SCRIPT])
            .args([app, new, old])
            .output()?;
        if ended.status.success() {
            Ok(())
        } else {
            Err(io::Error::from(io::ErrorKind::PermissionDenied))
        }
    }

    pub fn replace(app: &Path, bytes: &[u8]) -> Result<()> {
        put(app, bytes, as_administrator).map_err(|e| e.to_string())
    }
    fn put(
        app: &Path,
        bytes: &[u8],
        ask: impl Fn(&Path, &Path, &Path) -> io::Result<()>,
    ) -> io::Result<()> {
        // Moves work within one volume only.
        let volume = fs::symlink_metadata(app)?.dev();
        let same = |dir: &Path| dir.metadata().is_ok_and(|info| info.dev() == volume);
        let beside = app.parent().map(Path::to_owned);
        let folder = [Some(std::env::temp_dir()), beside]
            .into_iter()
            .flatten()
            .find(|dir| same(dir))
            .ok_or_else(|| io::Error::other("no room on the app's volume"))?;
        let work = tempfile::Builder::new()
            .prefix("Catalyst-update-")
            .tempdir_in(folder)?;
        let (new, old) = (work.path().join("new.app"), work.path().join("old.app"));
        fs::create_dir(&new)?;
        unpack(bytes, &new)?;
        let refused = |e: &io::Error| e.kind() == io::ErrorKind::PermissionDenied;
        let moved = swap(app, &new).or_else(|e| match refused(&e) {
            true => Err(e),
            false => shift(app, &new, &old),
        });
        if let Err(e) = moved {
            if !refused(&e) {
                return Err(e);
            }
            ask(app, &new, &old)?;
        }
        // Launch Services looks at the folder's time to see that it changed.
        let _ = fs::File::open(app).and_then(|f| f.set_modified(std::time::SystemTime::now()));
        Ok(())
    }

    #[cfg(test)]
    mod tests {
        use super::*;

        fn app(root: &Path, word: &str) -> PathBuf {
            let app = root.join("Catalyst.app");
            fs::create_dir_all(app.join("Contents/MacOS")).unwrap();
            fs::write(app.join("Contents/Info.plist"), word).unwrap();
            app
        }
        fn packed(root: &Path) -> Vec<u8> {
            // As the release packs it: without the files of macOS metadata.
            let done = std::process::Command::new("/usr/bin/tar")
                .env("COPYFILE_DISABLE", "1")
                .args(["-czf", "-", "-C"])
                .arg(root)
                .arg("Catalyst.app")
                .output()
                .unwrap();
            assert!(done.status.success());
            done.stdout
        }
        fn word(app: &Path) -> String {
            fs::read_to_string(app.join("Contents/Info.plist")).unwrap()
        }

        #[test]
        fn a_release_takes_the_place_of_the_app() {
            let (old, new) = (tempfile::tempdir().unwrap(), tempfile::tempdir().unwrap());
            let installed = app(old.path(), "old");
            app(new.path(), "new");
            let never = |_: &Path, _: &Path, _: &Path| panic!("nobody has to be asked");
            put(&installed, &packed(new.path()), never).unwrap();
            assert_eq!(word(&installed), "new");
            let mode = installed.metadata().unwrap().permissions().mode();
            assert_eq!(mode & 0o777, 0o755);
            assert_eq!(fs::read_dir(old.path()).unwrap().count(), 1);
        }

        #[test]
        fn a_release_that_cannot_be_used_leaves_the_app_alone() {
            let old = tempfile::tempdir().unwrap();
            let installed = app(old.path(), "old");
            for bytes in [&b"not an archive"[..], &[]] {
                assert!(replace(&installed, bytes).is_err());
                assert_eq!(word(&installed), "old");
            }
        }

        #[test]
        fn the_old_app_comes_back_when_the_new_one_cannot_take_its_place() {
            let old = tempfile::tempdir().unwrap();
            let installed = app(old.path(), "old");
            let (missing, aside) = (old.path().join("none"), old.path().join("aside"));
            assert!(shift(&installed, &missing, &aside).is_err());
            assert_eq!(word(&installed), "old");
        }

        #[test]
        fn the_app_is_found_around_its_program() {
            let app = Path::new("/Applications/Catalyst.app");
            let program = app.join("Contents/MacOS/openbox-desktop");
            assert_eq!(around(&program).as_deref(), Some(app));
            assert_eq!(around(Path::new("/usr/local/bin/openbox-desktop")), None);
        }
    }
}

#[cfg(test)]
mod tests;
