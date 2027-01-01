//! Resolve the subset of Catalyst CSS used by native components. Only explicit
//! root themes apply. The application chooses light or dark for system mode.
use std::{collections::HashMap, env, fs, path::PathBuf};

type Tokens = HashMap<String, String>;

fn read(dark: bool) -> Tokens {
    let mut tokens = Tokens::new();
    for name in ["tokens", "app-tokens", "theme"] {
        let path = format!("../desktop/src/styles/{name}.css");
        println!("cargo:rerun-if-changed={path}");
        let mut active = false;
        for line in fs::read_to_string(path).unwrap().lines() {
            if line.starts_with(":root") {
                active =
                    line == ":root {" || (dark && line.starts_with(":root[data-theme=\"dark\"]"));
            } else if line.starts_with('}') {
                active = false;
            } else if active
                && let Some((key, value)) = line
                    .trim()
                    .strip_prefix("--")
                    .and_then(|l| l.split_once(": "))
            {
                tokens.insert(key.into(), value.split(';').next().unwrap().into());
            }
        }
    }
    tokens
}

fn color(tokens: &Tokens, value: &str, depth: u8) -> [f32; 4] {
    assert!(depth < 16, "cyclic CSS reference at {value}");
    if let Some(key) = value
        .strip_prefix("var(--")
        .and_then(|v| v.strip_suffix(')'))
    {
        return color(tokens, &tokens[key], depth + 1);
    }
    if let Some(mix) = value
        .strip_prefix("color-mix(in srgb, ")
        .and_then(|v| v.strip_suffix(')'))
    {
        let (left, right) = mix.split_once(", ").unwrap();
        let (base, percent) = left.split_once(' ').unwrap();
        let a = color(tokens, base, depth + 1);
        let t = percent.strip_suffix('%').unwrap().parse::<f32>().unwrap() / 100.;
        assert_eq!(a[3], 1.);
        if right == "transparent" {
            return [a[0], a[1], a[2], t];
        }
        let b = color(tokens, right, depth + 1);
        assert_eq!(b[3], 1.);
        return std::array::from_fn(|i| a[i] * t + b[i] * (1. - t));
    }
    assert!(
        value.len() == 7 && value.starts_with('#'),
        "unsupported CSS color {value}"
    );
    let channel = |i| u8::from_str_radix(&value[i..i + 2], 16).unwrap() as f32 / 255.;
    [channel(1), channel(3), channel(5), 1.]
}

/// Which release this is and what the shipping app's configuration says about
/// updates, usage reports and feedback. Only an official build has any of it.
fn identity() {
    println!("cargo:rerun-if-env-changed=CATALYST_VERSION");
    println!("cargo:rerun-if-env-changed=CATALYST_UPDATE_KEY");
    println!("cargo:rerun-if-env-changed=OPENBOX_TEAM_ID");
    let official = env::var_os("CARGO_FEATURE_OFFICIAL").is_some();
    let version = env::var("CATALYST_VERSION")
        .ok()
        .filter(|v| official && !v.is_empty());
    let version = version.unwrap_or("0.0.0".into());
    println!("cargo:rustc-env=CATALYST_VERSION={version}");
    let mut plugins = serde_json::json!({});
    if official {
        let path = "../desktop/src-tauri/tauri.conf.json";
        println!("cargo:rerun-if-changed={path}");
        let config = fs::read_to_string(path).unwrap();
        let config: serde_json::Value = serde_json::from_str(&config).unwrap();
        assert_eq!(config["identifier"], "ai.openbox.desktop");
        plugins = config["plugins"].clone();
        let release = env::var("PROFILE").as_deref() == Ok("release");
        // A test of updates signs its own releases. A release never can.
        if let Ok(key) = env::var("CATALYST_UPDATE_KEY") {
            assert!(!release, "a release build has the shipping update key");
            plugins["updater"]["pubkey"] = key.into();
        }
        // The administrator step checks the engine against this team.
        if release && env::var("CARGO_CFG_TARGET_OS").as_deref() == Ok("macos") {
            let team = env::var("OPENBOX_TEAM_ID").unwrap_or_default();
            let known = |b: u8| b.is_ascii_uppercase() || b.is_ascii_digit();
            assert!(
                team.len() == 10 && team.bytes().all(known),
                "a release build of the app needs OPENBOX_TEAM_ID, the team that signs it"
            );
        }
        if env::var("CARGO_CFG_TARGET_OS").as_deref() == Ok("windows") {
            resources(&version);
        }
    }
    println!("cargo:rustc-env=CATALYST_PLUGINS={plugins}");
}

/// The icon and the version Explorer shows for the program.
fn resources(version: &str) {
    let numbers: Vec<u64> = version
        .split(['-', '+'])
        .next()
        .unwrap()
        .split('.')
        .map(|part| part.parse().unwrap())
        .collect();
    let packed = numbers.iter().fold(0, |all, n| all << 16 | n) << 16;
    let mut res = tauri_winres::WindowsResource::new();
    res.set_icon("../desktop/src-tauri/icons/icon.ico");
    res.set("ProductName", "Catalyst");
    res.set("FileDescription", "Catalyst");
    res.set("CompanyName", "OpenBox");
    res.set("ProductVersion", version);
    res.set("FileVersion", version);
    res.set_version_info(tauri_winres::VersionInfo::PRODUCTVERSION, packed);
    res.set_version_info(tauri_winres::VersionInfo::FILEVERSION, packed);
    res.compile().unwrap();
}

fn main() {
    identity();
    let mut code = String::new();
    for dark in [false, true] {
        let tokens = read(dark);
        if !dark {
            // These lengths and weights have no dark overrides.
            for key in [
                "radius-xs",
                "radius-sm",
                "radius-md",
                "radius-lg",
                "radius-xl",
                "font-size-text-sm",
                "font-size-text-xs",
                "line-height-text-sm",
                "line-height-text-xs",
                "font-weight-regular",
                "font-weight-medium",
            ] {
                let value = tokens[key].trim_end_matches("px").parse::<f32>().unwrap();
                let constant = key.replace('-', "_").to_ascii_uppercase();
                code.push_str(&format!("const {constant}: f32 = {value:?};\n"));
            }
        }
        let name = if dark { "dark" } else { "light" };
        code.push_str(&format!("fn {name}() -> Palette {{ Palette {{\n"));
        for (field, key) in [
            ("background", "surface-page"),
            ("foreground", "foreground"),
            ("muted", "muted-foreground"),
            ("border", "border"),
            ("card", "card"),
            ("icon_mark", "icon-mark"),
            ("icon_tile", "icon-tile"),
            ("icon_edge", "icon-edge"),
            ("primary", "primary"),
            ("primary_text", "primary-foreground"),
            ("sidebar", "sidebar"),
            ("accent", "card"),
            ("nav_text", "foreground"),
            ("secondary_text", "sidebar-foreground"),
            ("hover", "sidebar-accent"),
            ("ring", "ring"),
            ("input", "input"),
            ("sunken", "surface-sunken"),
            ("warning_surface", "color-bg-warning-primary"),
            ("dot_warning", "dot-warning"),
            ("error_surface", "color-bg-error-primary"),
            ("destructive", "destructive"),
            ("scrim", "scrim"),
            ("control_hover", "accent"),
            ("brand", "color-primary"),
            ("tint_brand", "brand-soft"),
            ("tint_brand_text", "brand-soft-fg"),
            ("error_icon", "color-fg-error-primary"),
            ("error_ink", "color-text-error-primary"),
            ("success_surface", "color-bg-success-primary"),
            ("success_ink", "color-fg-success-primary"),
            ("warning_ink", "color-fg-warning-primary"),
        ] {
            let channels = color(&tokens, &tokens[key], 0);
            code.push_str(&format!("{field}: srgb({channels:?}),\n"));
        }
        for (field, tone) in [
            ("danger", "error"),
            ("neutral", "neutral"),
            ("warning", "warning"),
            ("info", "brand"),
            ("success", "success"),
        ] {
            code.push_str(&format!("{field}: StateColors {{\n"));
            for (part, suffix) in [
                ("bg", "bg"),
                ("fg", "fg"),
                ("icon", "fg"),
                ("border", "border"),
            ] {
                let channels = color(&tokens, &tokens[&format!("badge-{tone}-{suffix}")], 0);
                code.push_str(&format!("{part}: srgb({channels:?}),\n"));
            }
            code.push_str("},\n");
        }
        // theme.css names one colour per activity, in the order work happens.
        let activity = [
            "color-brand-300",
            "color-brand-600",
            "color-brand-400",
            "color-brand-200",
            "color-brand-800",
            "color-fg-warning-secondary",
            "color-fg-quaternary",
        ]
        .map(|key| color(&tokens, &tokens[key], 0));
        code.push_str(&format!("activity: {activity:?}.map(srgb),\n"));
        // tabs.tsx draws an unselected tab in the foreground at 60 percent, and
        // in the muted ink on dark.
        let mut tab = color(
            &tokens,
            &tokens[if dark {
                "muted-foreground"
            } else {
                "foreground"
            }],
            0,
        );
        if !dark {
            tab[3] = 0.6;
        }
        code.push_str(&format!("tab_text: srgb({tab:?}),\n"));
        // Verdict chips have no border of their own.
        for (field, verdict) in [
            ("verdict_allow", "allow"),
            ("verdict_approval", "require-approval"),
            ("verdict_block", "block"),
        ] {
            code.push_str(&format!("{field}: StateColors {{\n"));
            for (part, suffix) in [("bg", "bg"), ("fg", "fg"), ("icon", "fg"), ("border", "bg")] {
                let channels = color(&tokens, &tokens[&format!("verdict-{verdict}-{suffix}")], 0);
                code.push_str(&format!("{part}: srgb({channels:?}),\n"));
            }
            code.push_str("},\n");
        }
        code.push_str("} }\n");
    }
    fs::write(
        PathBuf::from(env::var_os("OUT_DIR").unwrap()).join("palette.rs"),
        code,
    )
    .unwrap();
}
