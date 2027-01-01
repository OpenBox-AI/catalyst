//! Stands in for the window in the process tests: it runs one command per
//! line of input and prints every reply and signal. It answers a question
//! the shared source asks only with "no".
use rune_owner::{Embedding, Feedback, Folders, Owner, Signal, Updates, Version};
use serde_json::{json, Value};
use std::{
    collections::HashMap,
    io::{BufRead, Write},
    path::{Path, PathBuf},
    sync::Arc,
};

fn say(value: Value) {
    let mut out = std::io::stdout().lock();
    let _ = writeln!(out, "{value}").and_then(|()| out.flush());
}

/// A release feed that is one file: its version, then its contents.
struct Feed(PathBuf);
impl Feed {
    fn read(&self) -> Result<(String, String), String> {
        let text = std::fs::read_to_string(&self.0).map_err(|e| e.to_string())?;
        let (version, body) = text.split_once('\n').ok_or("no release")?;
        Ok((version.into(), body.into()))
    }
}
impl Updates for Feed {
    fn latest(&self, _: Vec<String>) -> Result<Option<String>, String> {
        self.read().map(|(version, _)| Some(version))
    }
    fn download(&self, _: &str, tell: &dyn Fn(usize, Option<u64>)) -> Result<Vec<u8>, String> {
        let (_, body) = self.read()?;
        if body.starts_with("damaged") {
            return Err("the signature did not match".into());
        }
        for part in body.as_bytes().chunks(4) {
            tell(part.len(), Some(body.len() as u64));
        }
        Ok(body.into_bytes())
    }
    fn verify(&self, release: &[u8]) -> Result<(), String> {
        let (_, body) = self.read()?;
        (release == body.as_bytes())
            .then_some(())
            .ok_or_else(|| "the signature did not match".into())
    }
    fn install(&self, release: &[u8]) -> Result<(), String> {
        std::fs::write(self.0.with_extension("installed"), release).map_err(|e| e.to_string())
    }
}

fn signalled(folder: &Path, signal: Signal) {
    match signal {
        Signal::Event(name, payload) => say(json!({"event":name,"payload":payload})),
        Signal::OpenWindow => say(json!({"signal":"open"})),
        Signal::ShowSettings => say(json!({"signal":"settings"})),
        Signal::Health {
            health,
            restart,
            waiting,
        } => say(json!({"signal":"health","health":health,"restart":restart,"waiting":waiting})),
        Signal::Protection(status) => say(json!({"signal":"protection","status":status})),
        Signal::Notify { title, body } => say(json!({"signal":"notify","title":title,"body":body})),
        Signal::Command(id) => say(json!({"signal":"command","id":id})),
        Signal::Shortcut(keys, _) => say(json!({"signal":"shortcut","keys":keys})),
        Signal::OpenUrl(url) => say(json!({"signal":"url","url":url})),
        Signal::Message(message) => {
            say(json!({"signal":"message","title":message.title}));
            (message.done)(false);
        }
        Signal::File(file) => {
            let name = file.save.clone().unwrap_or_else(|| "backup.zip".into());
            say(json!({"signal":"file","title":file.title,"save":file.save.is_some()}));
            (file.done)(Some(folder.join(name)));
        }
        Signal::OnMain(work) => work(),
        Signal::Exit { relaunch } => say(json!({"signal":"exit","relaunch":relaunch})),
    }
}

fn main() {
    let folder = PathBuf::from(std::env::var_os("HOME").unwrap());
    assert!(
        folder.join("only-for-tests").is_file(),
        "this never runs in a real home"
    );
    let updates = folder.join("feed");
    let plugins = if updates.is_file() {
        HashMap::from([(
            "updater".to_owned(),
            json!({"pubkey":"test","endpoints":["https://feed.invalid/latest.json"]}),
        )])
    } else {
        HashMap::new()
    };
    let embedding = || {
        let (place, lost) = (folder.clone(), folder.clone());
        let chatting = folder.join("chatting");
        Embedding {
            identifier: "ai.openbox.rune.test".into(),
            version: Version::parse("0.3.0").unwrap(),
            plugins: plugins.clone(),
            folders: Folders {
                data: folder.join("state"),
                cache: folder.join("cache"),
                resources: folder.join("app"),
            },
            updates: Some(Arc::new(Feed(updates.clone()))),
            before_install: Box::new(move || {
                if chatting.exists() {
                    return Err("A chat is still working.".into());
                }
                Ok(())
            }),
            signal: Box::new(move |signal| signalled(&place, signal)),
            owns: Box::new(move || !lost.join("guest").exists()),
        }
    };
    let owner = Owner::new(embedding());
    let feedback = Feedback::new(embedding());
    for line in std::io::stdin().lock().lines().map_while(Result::ok) {
        let ask: Value = serde_json::from_str(&line).unwrap();
        let id = ask["id"].clone();
        match ask["command"].as_str().unwrap() {
            "commands" => say(json!({"id":id,"ok":rune_owner::COMMANDS})),
            "opened" => owner.opened(),
            "start" => owner.start(ask["args"]["deliberate"] == true),
            "check_for_updates" => owner.check_for_updates(),
            "protection_menu" => owner.protection_menu(),
            "feedback" => {
                feedback.register();
                say(json!({"id":id,"ok":{"enabled":feedback.enabled(),"taken":feedback.taken()}}))
            }
            "feedback_send" => feedback.send(ask["args"].clone(), move |reply| {
                say(match reply {
                    Ok(value) => json!({"id":id,"ok":value}),
                    Err(error) => json!({"id":id,"error":error}),
                })
            }),
            "finishing" => say(json!({"id":id,"ok":owner.finishing()})),
            command => {
                let guest = folder.join("guest").exists();
                // An administrator prompt can never be reached from here.
                assert!(
                    guest || ask["args"]["allow"] != true && command != "run_admin",
                    "tests never ask an administrator"
                );
                let name = id.clone();
                let told = Arc::new(move |event| say(json!({"id":name,"progress":event})));
                owner.call(command, ask["args"].clone(), Some(told), move |reply| {
                    say(match reply {
                        Ok(value) => json!({"id":id,"ok":value}),
                        Err(error) => json!({"id":id,"error":error}),
                    })
                });
            }
        }
    }
    owner.shutdown();
    say(json!({"signal":"ended"}));
}
