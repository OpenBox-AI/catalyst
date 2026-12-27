//! GitHub's Latest link omits RCs and returns 404 until the first stable release.
//! Select a tag from the public release list, then let Tauri handle its feed.
use semver::Version;
use serde::Deserialize;
use std::time::Duration;
use tauri_plugin_updater::Result;

const STABLE: &str = "https://github.com/OpenBox-AI/catalyst/releases/latest/download/latest.json";
const RELEASES: &str = "https://api.github.com/repos/OpenBox-AI/catalyst/releases";

fn is_rc(version: &Version) -> bool {
    version
        .pre
        .as_str()
        .strip_prefix("rc.")
        .is_some_and(|n| !n.is_empty() && n.bytes().all(|b| b.is_ascii_digit()))
}

pub(super) fn discover(current: &Version, config: Option<&serde_json::Value>) -> bool {
    is_rc(current)
        && config
            .and_then(|c| c["endpoints"].as_array())
            .is_some_and(|urls| urls.len() == 1 && urls[0] == STABLE)
}

pub(super) fn manifest(version: &Version) -> Result<tauri::Url> {
    Ok(tauri::Url::parse(&format!(
        "https://github.com/OpenBox-AI/catalyst/releases/download/v{version}/latest.json"
    ))?)
}

#[derive(Deserialize)]
struct Release {
    tag_name: String,
    draft: bool,
    prerelease: bool,
}

impl Release {
    fn candidate(&self, current: &Version) -> Option<Version> {
        let version = Version::parse(self.tag_name.strip_prefix('v')?).ok()?;
        if self.draft || !version.build.is_empty() || !version.cmp_precedence(current).is_gt() {
            return None;
        }
        let eligible = if self.prerelease {
            is_rc(&version)
        } else {
            version.pre.is_empty()
        };
        eligible.then_some(version)
    }
}

fn select(current: &Version, previous: Option<Version>, page: &[Release]) -> Option<Version> {
    previous
        .into_iter()
        .chain(page.iter().filter_map(|r| r.candidate(current)))
        .max_by(|a, b| {
            a.pre
                .is_empty()
                .cmp(&b.pre.is_empty())
                .then_with(|| a.cmp_precedence(b))
        })
}

pub(super) async fn latest(current: &Version) -> Result<Option<Version>> {
    let client = crate::net::client(Duration::from_secs(15))?;
    let mut best = None;
    let mut page = 1;
    loop {
        let releases = client
            .get(format!("{RELEASES}?per_page=100&page={page}"))
            .send()
            .await?
            .error_for_status()?
            .json::<Vec<Release>>()
            .await?;
        best = select(current, best, &releases);
        if releases.len() < 100 {
            return Ok(best);
        }
        page += 1;
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn version(value: &str) -> Version {
        Version::parse(value).unwrap()
    }

    fn release(tag: &str) -> Release {
        Release {
            tag_name: tag.into(),
            draft: false,
            prerelease: tag.contains('-'),
        }
    }

    #[test]
    fn discovery_is_only_for_official_rc_builds() {
        let config = serde_json::json!({"endpoints": [STABLE]});
        let rc = version("0.3.0-rc.10");
        assert!(discover(&rc, Some(&config)));
        for installed in ["0.3.0", "0.3.0-dev", "0.3.0-rc.test", "0.3.0-rc.1.extra"] {
            assert!(!discover(&version(installed), Some(&config)));
        }
        let custom = serde_json::json!({"endpoints": ["https://example.org/latest.json"]});
        assert!(!discover(&rc, Some(&custom)));
    }

    #[test]
    fn newest_eligible_stable_wins_across_pages_even_over_a_higher_rc() {
        let current = version("0.3.0-rc.9");
        let first = select(&current, None, &[release("v0.5.0-rc.1"), release("v0.2.9")]);
        assert_eq!(first, Some(version("0.5.0-rc.1")));
        let next = select(&current, first, &[release("v0.3.0")]);
        assert_eq!(next, Some(version("0.3.0")));
        let last = select(
            &current,
            next,
            &[release("v0.3.2"), release("v0.3.1"), release("v0.6.0-rc.3")],
        );
        assert_eq!(last, Some(version("0.3.2")));
    }

    #[test]
    fn without_a_stable_release_choose_by_numeric_rc_order_and_pin_the_tag() {
        let current = version("0.3.0-rc.8");
        let page = [release("v0.3.0-rc.10"), release("v0.3.0-rc.9")];
        let selected = select(&current, None, &page).unwrap();
        assert_eq!(
            manifest(&selected).unwrap().as_str(),
            "https://github.com/OpenBox-AI/catalyst/releases/download/v0.3.0-rc.10/latest.json"
        );
        assert_eq!(select(&selected, None, &page), None);
    }

    #[test]
    fn ignore_unpublished_unrelated_and_inconsistent_tags() {
        let page = [
            Release {
                draft: true,
                ..release("v1.0.0")
            },
            Release {
                prerelease: true,
                ..release("v2.0.0")
            },
            Release {
                prerelease: false,
                ..release("v3.0.0-rc.1")
            },
            release("v0.4.0-beta.1"),
            release("jev-models-v2"),
            release("v0.3.0-rc.11/other"),
            release("v0.3.0-rc.9+build"),
        ];
        assert_eq!(select(&version("0.3.0-rc.9"), None, &page), None);
    }
}
