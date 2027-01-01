//! The list of chats the CLI kept before it began to prepare a newer one.
//!
//! While a list is rebuilt the versioned view holds none, and the command
//! that prints one looks at every chat. The rebuild leaves the previous list
//! in place until it commits, so a window can show that one meanwhile. It is
//! never an answer: whoever shows it says so and goes on reading.
//!
//! The table is not part of the versioned views. It is read only in the exact
//! format this app was built for, and every other store has no last list.
use crate::store;
use rusqlite::{params, OptionalExtension};
use std::{
    path::PathBuf,
    time::{Duration, SystemTime, UNIX_EPOCH},
};

/// `meta.schema_version` of the stores this knows.
const FORMAT: &str = "21";
/// The version of the CLI's list document.
const DOCUMENT: i64 = 1;
/// A service that works replaces a list within a minute or two.
const RECENT: Duration = Duration::from_secs(10 * 60);
const CAP: usize = 8 << 20;
const ZSTD: u8 = 0x01;

/// The store of this user, where the shared reader looks for it too.
pub fn home_store() -> Option<PathBuf> {
    let named = std::env::var("OPENBOX_HOME").ok();
    crate::install::openbox_home(named, crate::install::home_dir())
        .map(|home| store::store_path(&home))
}

/// The CLI's own output as it was when the list was last built.
pub fn last_list(path: &std::path::Path, args: &[String], now: SystemTime) -> Option<String> {
    let read = store::cached_read(args, None).filter(|read| read.kind == "session_list")?;
    let conn = store::open_read_only(path).ok()?;
    let row = conn
        .query_row(
            "SELECT (SELECT value FROM meta WHERE key='schema_version'),
                    (SELECT value FROM meta WHERE key='read_contract'), version, built_at, json
             FROM doc_cache WHERE kind=?1 AND key=?2",
            params![read.kind, read.key],
            |r| {
                Ok((
                    r.get::<_, String>(0)?,
                    r.get::<_, String>(1)?,
                    r.get::<_, i64>(2)?,
                    r.get::<_, i64>(3)?,
                    r.get::<_, Vec<u8>>(4)?,
                ))
            },
        )
        .optional()
        .ok()??;
    let (format, contract, version, built_at, blob) = row;
    if format != FORMAT || contract != store::READ_CONTRACT || version != DOCUMENT {
        return None;
    }
    let built = UNIX_EPOCH + Duration::from_nanos(u64::try_from(built_at).ok()?);
    // One from the future was built under another clock.
    if now.duration_since(built).ok()? > RECENT {
        return None;
    }
    let (&codec, frame) = blob.split_first()?;
    if codec != ZSTD {
        return None;
    }
    let mut out = Vec::new();
    let decoder = zstd::stream::read::Decoder::with_buffer(frame).ok()?;
    std::io::Read::read_to_end(&mut std::io::Read::take(decoder, CAP as u64 + 1), &mut out).ok()?;
    (out.len() <= CAP).then(|| String::from_utf8(out).ok())?
}
