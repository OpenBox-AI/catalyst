//! Captured tool input, with its fields in the order they were recorded.
//! serde_json sorts object keys, which would misreport what the agent sent.
use serde::de::{Deserialize, Deserializer, MapAccess, SeqAccess, Visitor};
use serde_json::Value;

#[derive(Clone, Debug, PartialEq)]
pub(super) enum Json {
    Object(Vec<(String, Json)>),
    Array(Vec<Json>),
    Leaf(Value),
}

impl<'de> Deserialize<'de> for Json {
    fn deserialize<D: Deserializer<'de>>(source: D) -> Result<Self, D::Error> {
        struct Ordered;
        macro_rules! leaf {
            ($($name:ident: $kind:ty),+) => {
                $(fn $name<E>(self, value: $kind) -> Result<Json, E> {
                    Ok(Json::Leaf(value.into()))
                })+
            };
        }
        impl<'de> Visitor<'de> for Ordered {
            type Value = Json;
            fn expecting(&self, f: &mut std::fmt::Formatter) -> std::fmt::Result {
                f.write_str("a JSON value")
            }
            leaf!(visit_bool: bool, visit_i64: i64, visit_u64: u64, visit_f64: f64, visit_str: &str);
            fn visit_unit<E>(self) -> Result<Json, E> {
                Ok(Json::Leaf(Value::Null))
            }
            fn visit_seq<A: SeqAccess<'de>>(self, mut seq: A) -> Result<Json, A::Error> {
                let mut items = Vec::new();
                while let Some(item) = seq.next_element()? {
                    items.push(item);
                }
                Ok(Json::Array(items))
            }
            fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Json, A::Error> {
                let mut fields: Vec<(String, Json)> = Vec::new();
                while let Some((key, value)) = map.next_entry::<String, Json>()? {
                    // A repeated key keeps its place and takes the later value.
                    match fields.iter_mut().find(|(k, _)| *k == key) {
                        Some(field) => field.1 = value,
                        None => fields.push((key, value)),
                    }
                }
                Ok(Json::Object(fields))
            }
        }
        source.deserialize_any(Ordered)
    }
}

/// A single value as text: 1.0 reads as 1.
pub(super) fn plain(value: &Value) -> Option<String> {
    Some(match value {
        Value::String(text) => text.clone(),
        Value::Bool(on) => on.to_string(),
        Value::Number(n) => match n.as_f64() {
            Some(f) if n.is_f64() && f.fract() == 0. && f.abs() < 1e15 => format!("{f:.0}"),
            _ => n.to_string(),
        },
        _ => return None,
    })
}

impl Json {
    pub(super) fn parse(raw: &str) -> Option<Self> {
        serde_json::from_str(raw).ok()
    }
    pub(super) fn text(&self) -> Option<&str> {
        match self {
            Json::Leaf(value) => value.as_str(),
            _ => None,
        }
    }
    pub(super) fn get(&self, key: &str) -> Option<&Json> {
        match self {
            Json::Object(fields) => fields.iter().find(|(k, _)| k == key).map(|(_, v)| v),
            _ => None,
        }
    }
    /// Two spaces a level, as the desktop app prints it.
    pub(super) fn pretty(&self) -> String {
        let mut out = String::new();
        self.write(&mut out, 0);
        out
    }
    fn write(&self, out: &mut String, depth: usize) {
        let (open, close, items): (_, _, Vec<(Option<&str>, &Json)>) = match self {
            Json::Leaf(value @ Value::Number(_)) => {
                return out.push_str(&plain(value).unwrap_or_default());
            }
            Json::Leaf(value) => return out.push_str(&value.to_string()),
            Json::Object(fields) => (
                '{',
                '}',
                fields.iter().map(|(k, v)| (Some(k.as_str()), v)).collect(),
            ),
            Json::Array(items) => ('[', ']', items.iter().map(|v| (None, v)).collect()),
        };
        out.push(open);
        let last = items.len();
        for (i, (key, value)) in items.into_iter().enumerate() {
            out.push('\n');
            out.push_str(&"  ".repeat(depth + 1));
            if let Some(key) = key {
                out.push_str(&format!("{}: ", Value::from(key)));
            }
            value.write(out, depth + 1);
            if i + 1 < last {
                out.push(',');
            }
        }
        if last > 0 {
            out.push('\n');
            out.push_str(&"  ".repeat(depth));
        }
        out.push(close);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn printing_keeps_the_recorded_order_and_the_desktop_layout() {
        let raw =
            r#"{"file_path":"/a","content":"x\n","z":[1.0,{"b":true,"a":null}],"e":{},"f":[]}"#;
        assert_eq!(
            Json::parse(raw).unwrap().pretty(),
            "{\n  \"file_path\": \"/a\",\n  \"content\": \"x\\n\",\n  \"z\": [\n    1,\n    {\n      \"b\": true,\n      \"a\": null\n    }\n  ],\n  \"e\": {},\n  \"f\": []\n}"
        );
        assert_eq!(
            Json::parse(r#"{"a":1,"b":2,"a":3}"#).unwrap().pretty(),
            "{\n  \"a\": 3,\n  \"b\": 2\n}"
        );
        assert!(Json::parse(r#"{"a":"#).is_none());
    }
}
