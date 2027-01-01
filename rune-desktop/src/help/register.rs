//! The release's React feature register is the single source of names and routes.
//! Accept its literal array of objects only. Never execute TypeScript in the app.
use super::Section;
use icu_normalizer::DecomposingNormalizerBorrowed;
use icu_properties::{CodePointSetData, props::Diacritic};
use serde::Deserialize;
use std::sync::LazyLock;

const SOURCE: &str = include_str!("../../../desktop/src/ui/features.ts");

#[derive(Deserialize, Debug)]
#[serde(deny_unknown_fields)]
pub(super) struct Feature {
    pub id: String,
    pub name: String,
    pub area: String,
    pub benefit: String,
    pub limits: Option<String>,
    pub kind: Option<String>,
    open: Option<String>,
    #[serde(default)]
    aliases: Vec<String>,
    #[serde(skip)]
    index: String,
}
impl Feature {
    pub fn destination(&self, windows: bool) -> Option<Section> {
        if self.kind.is_some() {
            return None;
        }
        let id = self.open.as_deref()?;
        let section = if id == "settings" {
            Section::Settings
        } else {
            Section::from_menu(&format!("section:{id}"))?
        };
        if windows && section == Section::Vault {
            return None;
        }
        Some(section)
    }
}

#[derive(Default)]
pub(super) struct Directory {
    pub areas: Vec<String>,
    pub features: Vec<Feature>,
}
fn fold(s: &str) -> String {
    let marks = CodePointSetData::new::<Diacritic>();
    DecomposingNormalizerBorrowed::new_nfd()
        .normalize_iter(s.chars())
        .filter(|&ch| !marks.contains(ch))
        .collect::<String>()
        .to_lowercase()
}

// Feature values are JSON strings or arrays of strings. Quote only bare keys
// outside strings so colons and punctuation in the handbook copy stay intact.
fn object(line: &str) -> Option<Feature> {
    let mut input = line.trim().trim_end_matches(',');
    let mut out = String::with_capacity(input.len());
    while !input.is_empty() {
        let n = match input.as_bytes()[0] {
            b'"' => {
                let mut string = serde_json::Deserializer::from_str(input).into_iter::<String>();
                string.next()?.ok()?;
                let n = string.byte_offset();
                out.push_str(&input[..n]);
                n
            }
            b'a'..=b'z' => {
                let n = input.find(':')?;
                if !input[..n].bytes().all(|b| b.is_ascii_alphabetic()) {
                    return None;
                }
                out.push('"');
                out.push_str(&input[..n]);
                out.push('"');
                n
            }
            byte if byte.is_ascii() => {
                out.push(byte as char);
                1
            }
            _ => return None,
        };
        input = &input[n..];
    }
    serde_json::from_str(&out).ok()
}
impl Directory {
    fn parse() -> Option<Self> {
        let (_, areas) = SOURCE.split_once("export const FEATURE_AREAS = ")?;
        let areas: Vec<String> = serde_json::from_str(areas.split_once(" as const;")?.0).ok()?;
        let data = SOURCE
            .split_once("export const FEATURES: readonly Feature[] = [")?
            .1
            .split_once("\n];")?
            .0;
        let mut features = Vec::new();
        for row in data.lines().filter(|line| !line.trim().is_empty()) {
            let mut feature = object(row)?;
            feature.index = fold(&format!(
                "{} {} {} {} {}",
                feature.id,
                feature.name,
                feature.area,
                feature.benefit,
                feature.aliases.join(" ")
            ));
            features.push(feature);
        }
        Some(Self { areas, features })
    }
    pub fn feature(&self, id: &str) -> Option<&Feature> {
        self.features.iter().find(|f| f.id == id)
    }
    pub fn search(
        &self,
        query: &str,
        area: Option<&str>,
        pins: Option<&[String]>,
    ) -> Vec<&Feature> {
        let query = fold(query);
        self.features
            .iter()
            .filter(|f| {
                area.is_none_or(|a| a == f.area)
                    && pins.is_none_or(|ids| ids.contains(&f.id))
                    && query.split_whitespace().all(|w| f.index.contains(w))
            })
            .collect()
    }
}
pub(super) fn register() -> &'static Directory {
    static DIRECTORY: LazyLock<Directory> =
        LazyLock::new(|| Directory::parse().unwrap_or_default());
    &DIRECTORY
}
