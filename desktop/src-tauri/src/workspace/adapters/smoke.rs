//! Manual qualification with a locally selected binary and disposable roots.
use super::*;
use std::{env, path::Path, time::Duration};
use tokio::time::timeout;

async fn next(s: &mut Session, c: &mut Process) -> Vec<Received> {
    let frame = c.read().await.unwrap();
    let (writes, events) = s.receive(&frame).unwrap();
    for f in writes {
        write(c, f).await.unwrap()
    }
    events
}
struct Trial<'a> {
    provider: Provider,
    root: &'a Path,
    home: &'a Path,
    name: String,
    marker: String,
    invoke: bool,
}
impl Trial<'_> {
    async fn exercise(&self, resume: Option<&str>) -> String {
        let Self {
            provider,
            root,
            home,
            name,
            marker,
            invoke,
        } = self;
        use crate::workspace::qualification::{account, environment};
        let exe = std::path::PathBuf::from(env::var_os("OPENBOX_TEST_AGENT_BIN").unwrap());
        assert!(exe.is_absolute());
        let mut cmd = crate::no_console::command(&exe);
        cmd.env_clear().current_dir(root);
        let mut s = if *provider == Provider::Muse {
            cmd.envs(
                ["PATH", "TMPDIR", "LANG"]
                    .into_iter()
                    .filter_map(|k| env::var_os(k).map(|v| (k, v))),
            )
            .envs([("HOME", home)]);
            Session::new(*provider, root.to_str().unwrap(), resume)
        } else {
            let vars = environment(*provider).await;
            let (_, identity) = timeout(Duration::from_secs(12), account(*provider, &exe, &vars))
                .await
                .unwrap()
                .expect("account preflight");
            cmd.envs(vars);
            Session::bound(*provider, root.to_str().unwrap(), resume, &identity)
        };
        let mut args = s.args();
        if *provider == Provider::Muse {
            assert_eq!(args.pop().as_deref(), Some("meta"));
            args.push("echo".into());
        }
        cmd.args(args);
        if *provider == Provider::ClaudeCode {
            cmd.args(["--strict-mcp-config", "--tools", "", "--max-turns", "2"]);
        }
        let mut c = Process::spawn(cmd).await.unwrap();
        let result = timeout(Duration::from_secs(30), s.initialize(&mut c, resume))
            .await
            .unwrap();
        eprintln!("{} initialize {result:?}", provider.key());
        result.unwrap();
        let thread = s.thread.clone().unwrap();
        timeout(Duration::from_secs(20), async {
            while !s.catalog.iter().any(|(_, e)| e.name == *name) {
                next(&mut s, &mut c).await;
            }
        })
        .await
        .expect("project command missing");
        let other = if name.ends_with('a') {
            "obx-trial-b"
        } else {
            "obx-trial-a"
        };
        assert!(!s.catalog.iter().any(|(_, e)| e.name == other));
        let id = s
            .catalog
            .iter()
            .find(|(_, e)| e.name == *name && e.enabled)
            .unwrap()
            .0
            .clone();
        let old = json!({"type":"send","entry":id,"revision":s.revision,"text":"Return only the marker in this skill."});
        eprintln!("catalog {} entries {} isolated true", name, s.catalog.len());
        if *provider == Provider::Codex && resume.is_none() {
            let changed = root.join(".agents/skills").join(name).join("SKILL.md");
            let content = std::fs::read_to_string(&changed)
                .unwrap()
                .replace("Initial description", "Updated description");
            std::fs::write(changed, content).unwrap();
            for f in s.encode(&json!({"type":"reload"})).unwrap() {
                write(&mut c, f).await.unwrap()
            }
            assert_eq!(s.encode(&old).err(), Some(Reason::Stale));
            timeout(Duration::from_secs(20), async {
                while !s
                    .catalog
                    .iter()
                    .any(|(_, e)| e.name == *name && e.description.contains("Updated description"))
                {
                    next(&mut s, &mut c).await;
                }
            })
            .await
            .expect("reload");
            eprintln!("updated metadata observed and old selection rejected");
        }
        if *invoke && resume.is_none() && name.ends_with('a') {
            let id = s
                .catalog
                .iter()
                .find(|(_, e)| e.name == *name && e.enabled)
                .unwrap()
                .0
                .clone();
            let body = json!({"type":"send","entry":id,"revision":s.revision,"text":"Return only the marker in this skill."});
            for f in s.encode(&body).unwrap() {
                write(&mut c, f).await.unwrap()
            }
            let mut text = String::new();
            timeout(Duration::from_secs(90), async {
                loop {
                    for (k, t, _, _, _) in next(&mut s, &mut c).await {
                        match k {
                            Kind::Text => text.push_str(&t),
                            Kind::Completed => return,
                            Kind::Error | Kind::Permission | Kind::Cancelled => {
                                panic!("unexpected outcome {k:?}")
                            }
                            _ => {}
                        }
                    }
                }
            })
            .await
            .expect("turn timeout");
            assert!(text.contains(marker), "missing skill marker");
            eprintln!("hidden marker confirmed");
        }
        c.stop().await;
        thread
    }
}
#[tokio::test]
#[ignore = "manual local trial with verified CLI and explicit usage consent"]
async fn installed_agent() {
    let provider = match env::var("OPENBOX_TEST_AGENT").unwrap().as_str() {
        "codex" => Provider::Codex,
        "claude-code" => Provider::ClaudeCode,
        "muse" => Provider::Muse,
        _ => panic!("unknown agent"),
    };
    let mode = env::var("OPENBOX_TEST_MODE").unwrap();
    assert!(matches!(mode.as_str(), "inspect" | "invoke"));
    let dir = tempfile::tempdir().unwrap();
    let home = dir.path().join("home");
    std::fs::create_dir(&home).unwrap();
    for letter in ["b", "a"] {
        let root = dir.path().join(letter).join("demo");
        let name = format!("obx-trial-{letter}");
        let marker = token();
        let folder = if provider == Provider::ClaudeCode {
            ".claude"
        } else {
            ".agents"
        };
        let skill = root.join(folder).join("skills").join(&name);
        std::fs::create_dir_all(&skill).unwrap();
        std::fs::write(skill.join("SKILL.md"),format!("---\nname: {name}\ndescription: Initial description for an isolated local check\n---\nReply with exactly {marker}. Do not call tools.")).unwrap();
        assert!(crate::no_console::command("git")
            .args(["init", "-q"])
            .current_dir(&root)
            .status()
            .unwrap()
            .success());
        let root = root.canonicalize().unwrap();
        let trial = Trial {
            provider,
            root: &root,
            home: &home,
            name,
            marker,
            invoke: mode == "invoke",
        };
        let id = trial.exercise(None).await;
        if trial.invoke && letter == "a" {
            let resumed = trial.exercise(Some(&id)).await;
            assert!(resumed == id);
            eprintln!("reconnected to same session");
        }
    }
}
