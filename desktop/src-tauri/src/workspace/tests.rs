use super::*;
use serde_json::json;
use std::path::Path;

// The desktop test environment already requires Node. This local protocol peer
// uses only stdin/stdout and never reads a real project or provider profile.
const PEER: &str = r#"
let sequence=0;
require('node:readline').createInterface({input:process.stdin}).on('line',line=>{
 const {run,generation,turn,body}=JSON.parse(line);
 const emit=(type,text='',actionId)=>console.log(JSON.stringify({run,generation,turn,sequence:++sequence,type,text,actionId}));
 if(body.type==='cancel'){emit('cancelled');return}
 if(body.type==='permission'){emit('completed',String(body.allow));return}
 if(body.text==='wait')return;
 if(body.text==='disconnect')process.exit(1);
 if(body.text==='deny'){emit('permission','Review','action');return}
 emit('text',body.text);emit('completed');
});
"#;

impl Resolver for Profile {
    async fn inspect(&self, _: Provider, _: &Path, _: Option<&str>) -> Result<Profile, Reason> {
        Ok(self.clone())
    }
}
fn profile() -> Profile {
    let executable = std::env::split_paths(&std::env::var_os("PATH").unwrap())
        .map(|p| p.join(if cfg!(windows) { "node.exe" } else { "node" }))
        .find(|p| p.is_file())
        .expect("desktop tests require Node on PATH")
        .canonicalize()
        .unwrap();
    Profile {
        executable,
        agent_version: "1".into(),
        source: "isolated".into(),
        account: "account".into(),
        identity: "test".into(),
        account_generation: "test".into(),
        api_billing: Some(false),
        sign_in: false,
        items: vec!["cancel".into()],
        args: vec!["-e".into(), PEER.into()],
        env: vec![],
        resume: None,
    }
}
fn setup() -> (Host, tempfile::TempDir, String) {
    let host = Host::default();
    let dir = tempfile::tempdir().unwrap();
    let (project, _) = host
        .projects
        .lock()
        .unwrap()
        .insert("main", project::select(dir.path().into()).unwrap())
        .unwrap();
    (host, dir, project)
}
async fn inspect(host: &Host, p: &Profile, key: &str) -> Result<String, Reason> {
    let action = Action::Inspect {
        project: key.into(),
        provider: Provider::Codex,
        session_ref: p.resume.as_ref().map(|x| x.session_ref.clone()),
    };
    let Reply::Disclosure { ticket, .. } = host.request(p, token(), action).await? else {
        panic!()
    };
    Ok(ticket)
}
async fn open(host: &Host, p: &Profile, key: &str) -> (String, u32) {
    let ticket = inspect(host, p, key).await.unwrap();
    let start = if p.resume.is_some() {
        Action::Resume {
            mode: Mode::Execute,
            ticket,
            trust: true,
            consent: true,
        }
    } else {
        Action::Start {
            mode: Mode::Execute,
            ticket,
            trust: true,
            consent: true,
        }
    };
    let Reply::Started {
        run, generation, ..
    } = host.request(p, token(), start).await.unwrap()
    else {
        panic!()
    };
    (run, generation)
}
async fn snapshot(h: &Host, p: &Profile, run: &str, generation: u32, seq: u64) -> Vec<Event> {
    timeout(Duration::from_secs(5), async {
        loop {
            let a = Action::Reconnect {
                run: run.into(),
                generation,
                after: 0,
            };
            if let Reply::Snapshot {
                sequence, events, ..
            } = h.request(p, token(), a).await.unwrap()
            {
                if sequence >= seq {
                    return events;
                }
            }
            tokio::time::sleep(Duration::from_millis(10)).await;
        }
    })
    .await
    .unwrap()
}

#[test]
fn strict_envelope_and_provider_names() {
    for provider in ["claude-code", "codex", "muse"] {
        let mut req = json!({"action":"inspect","version":1,"id":token(),"project":"key","provider":provider});
        assert!(parse(req.clone()).is_ok());
        req["executable"] = json!("/untrusted");
        assert!(parse(req).is_err());
    }
    for action in ["pickProject", "close", "unexpected"] {
        assert!(parse(json!({"version":2,"id":token(),"action":action})).is_err());
    }
    assert!(parse(json!({"version":1,"id":token(),"action":"pickProject","path":"fake"})).is_err());
}

#[tokio::test]
async fn refusal_and_changed_disclosures_never_spawn() {
    let (h, _dir, key) = setup();
    let mut p = profile();
    p.api_billing = None;
    assert_eq!(
        inspect(&h, &p, &key).await.err(),
        Some(Reason::UnknownBilling)
    );
    p.api_billing = Some(true);
    for (trust, consent) in [(false, true), (true, false)] {
        let ticket = inspect(&h, &p, &key).await.unwrap();
        let a = Action::Start {
            mode: Mode::Execute,
            ticket,
            trust,
            consent,
        };
        assert_eq!(
            h.request(&p, token(), a).await.err(),
            Some(Reason::ConsentRequired)
        );
    }
    p.api_billing = Some(false);
    p.sign_in = true;
    let ticket = inspect(&h, &p, &key).await.unwrap();
    assert_eq!(
        h.request(
            &p,
            token(),
            Action::Start {
                mode: Mode::Execute,
                ticket,
                trust: true,
                consent: false
            }
        )
        .await
        .err(),
        Some(Reason::ConsentRequired)
    );
    let ticket = inspect(&h, &p, &key).await.unwrap();
    p.account = "other".into();
    assert_eq!(
        h.request(
            &p,
            token(),
            Action::Start {
                mode: Mode::Execute,
                ticket,
                trust: true,
                consent: true
            }
        )
        .await
        .err(),
        Some(Reason::AccountChanged)
    );
    p.executable = PathBuf::from("missing");
    assert_eq!(inspect(&h, &p, &key).await.err(), Some(Reason::Unavailable));
    assert_eq!(h.sessions.lock().await.generation, 0);
}
#[tokio::test]
async fn resume_requires_matching_exclusive_evidence() {
    let (h, dir, key) = setup();
    let mut p = profile();
    let root = dunce::canonicalize(dir.path()).unwrap();
    let b = Binding {
        session_ref: "ref".into(),
        thread: "thread".into(),
        account: p.account.clone(),
        root: root.clone(),
        exclusive: true,
    };
    for bad in [
        Binding {
            exclusive: false,
            ..b.clone()
        },
        Binding {
            account: "different".into(),
            ..b.clone()
        },
        Binding {
            root: root.join("moved"),
            ..b.clone()
        },
        Binding {
            thread: String::new(),
            ..b.clone()
        },
    ] {
        p.resume = Some(bad);
        assert_eq!(
            inspect(&h, &p, &key).await.err(),
            Some(Reason::UnsafeResume)
        );
    }
    p.resume = Some(b);
    let (run, generation) = open(&h, &p, &key).await;
    let ticket = inspect(&h, &p, &key).await.unwrap();
    assert_eq!(
        h.request(
            &p,
            token(),
            Action::Resume {
                mode: Mode::Execute,
                ticket,
                trust: true,
                consent: true
            }
        )
        .await
        .err(),
        Some(Reason::UnsafeResume)
    );
    p.account.clear();
    assert_eq!(
        h.request(
            &p,
            token(),
            Action::Reconnect {
                run,
                generation,
                after: 0
            }
        )
        .await
        .err(),
        Some(Reason::AccountChanged)
    );
    h.drain().await;
}
#[tokio::test]
async fn replay_is_idempotent_and_permissions_are_turn_bound() {
    let (h, _dir, key) = setup();
    let p = profile();
    let (run, generation) = open(&h, &p, &key).await;
    let send = |text: &str| Action::Send {
        attachments: vec![],
        run: run.clone(),
        generation,
        text: text.into(),
    };
    let turn = token();
    for _ in 0..2 {
        assert!(matches!(
            h.request(&p, turn.clone(), send("deny")).await,
            Ok(Reply::Accepted { .. })
        ));
    }
    assert!(h.before_install().is_err());
    assert_eq!(
        h.request(&p, turn.clone(), send("changed")).await.err(),
        Some(Reason::Invalid)
    );
    let events = snapshot(&h, &p, &run, generation, 1).await;
    assert_eq!(events[0].kind, Kind::Permission);
    let answer = |generation| Action::Permission {
        run: run.clone(),
        generation,
        turn: turn.clone(),
        action_id: "action".into(),
        allow: false,
    };
    assert_eq!(
        h.request(&p, token(), answer(generation + 1)).await.err(),
        Some(Reason::Stale)
    );
    h.request(&p, token(), answer(generation)).await.unwrap();
    assert_eq!(
        h.request(&p, token(), answer(generation)).await.err(),
        Some(Reason::Stale)
    );
    let events = snapshot(&h, &p, &run, generation, 2).await;
    assert_eq!(events[1].text, "false");
    let turn = token();
    h.request(&p, turn.clone(), send("wait")).await.unwrap();
    h.request(
        &p,
        token(),
        Action::Cancel {
            run: run.clone(),
            generation,
            turn,
        },
    )
    .await
    .unwrap();
    assert_eq!(
        snapshot(&h, &p, &run, generation, 3).await[2].kind,
        Kind::Cancelled
    );
    h.request(&p, token(), send("disconnect")).await.unwrap();
    let events = snapshot(&h, &p, &run, generation, 4).await;
    assert_eq!(events[3].kind, Kind::Error);
    assert!(events[3].text.is_empty());
    h.drain().await;
    assert!(h.sessions.lock().await.runs.is_empty());
    assert_eq!(
        h.request(&p, token(), send("no")).await.err(),
        Some(Reason::Closed)
    );
}

#[tokio::test]
async fn provider_keys_share_the_same_local_lifecycle_without_a_real_account() {
    let (h, _dir, key) = setup();
    let p = profile();
    for provider in [Provider::ClaudeCode, Provider::Codex, Provider::Muse] {
        let action = Action::Inspect {
            project: key.clone(),
            provider,
            session_ref: None,
        };
        let Reply::Disclosure { ticket, .. } = h.request(&p, token(), action).await.unwrap() else {
            panic!()
        };
        let Reply::Started {
            run, generation, ..
        } = h
            .request(
                &p,
                token(),
                Action::Start {
                    mode: Mode::Execute,
                    ticket,
                    trust: true,
                    consent: false,
                },
            )
            .await
            .unwrap()
        else {
            panic!()
        };
        let text = "literal $skill /help ' \" \n test";
        h.request(
            &p,
            token(),
            Action::Send {
                attachments: vec![],
                run: run.clone(),
                generation,
                text: text.into(),
            },
        )
        .await
        .unwrap();
        let events = snapshot(&h, &p, &run, generation, 2).await;
        assert_eq!(events[0].text, text);
        assert_eq!(events[1].kind, Kind::Completed);
        let cursor = || Action::Reconnect {
            run: run.clone(),
            generation,
            after: 999,
        };
        assert!(matches!(
            h.request(&p, token(), cursor()).await,
            Ok(Reply::Snapshot {
                gap: true,
                session_ref: None,
                disconnected: false,
                ..
            })
        ));
        h.request(
            &p,
            token(),
            Action::Close {
                run: run.clone(),
                generation,
            },
        )
        .await
        .unwrap();
        assert_eq!(
            h.request(&p, token(), cursor()).await.err(),
            Some(Reason::Stale)
        );
    }
    let guard = h.before_install().unwrap();
    assert_eq!(inspect(&h, &p, &key).await.err(), Some(Reason::Busy));
    drop(guard);
    assert!(inspect(&h, &p, &key).await.is_ok());
}

#[tokio::test]
async fn ignored_interruption_ends_with_a_disconnected_snapshot() {
    let (h, _dir, key) = setup();
    let mut p = profile();
    p.args[1] = PEER.replace("emit('cancelled');return", "return");
    let (run, generation) = open(&h, &p, &key).await;
    let turn = token();
    h.request(
        &p,
        turn.clone(),
        Action::Send {
            attachments: vec![],
            run: run.clone(),
            generation,
            text: "wait".into(),
        },
    )
    .await
    .unwrap();
    h.request(
        &p,
        token(),
        Action::Cancel {
            run: run.clone(),
            generation,
            turn,
        },
    )
    .await
    .unwrap();
    let events = snapshot(&h, &p, &run, generation, 1).await;
    assert_eq!(events[0].kind, Kind::Error);
    assert!(matches!(
        h.request(
            &p,
            token(),
            Action::Reconnect {
                run,
                generation,
                after: 1
            }
        )
        .await,
        Ok(Reply::Snapshot {
            disconnected: true,
            pending_action_id: None,
            turn: None,
            ..
        })
    ));
    h.drain().await;
}

#[test]
fn recorded_selection_accepts_only_a_reference() {
    let reference = format!("sref1_{}", "a".repeat(64));
    let mut request =
        json!({"version":1, "id":token(), "action":"selectProject", "sessionRef":reference});
    assert!(
        matches!(parse(request.clone()), Ok((_, Action::SelectProject {session_ref})) if session_ref == reference)
    );
    request["path"] = json!("/tmp");
    assert!(parse(request).is_err());
}

#[tokio::test]
async fn capability_inventory_is_scoped_to_the_live_disclosure() {
    let (h, _dir, project) = setup();
    let p = profile();
    let (run, generation) = open(&h, &p, &project).await;
    let request = |generation| Action::Capabilities {
        run: run.clone(),
        generation,
    };
    let reply = h.request(&p, token(), request(generation)).await.unwrap();
    let value = serde_json::to_value(reply).unwrap();
    let inventory = &value["inventory"];
    assert_eq!(inventory["version"], 1);
    assert_eq!(inventory["provider"], "codex");
    assert_eq!(inventory["project"], project);
    assert_eq!(inventory["run"], run);
    assert_eq!(inventory["generation"], generation);
    assert_eq!(inventory["maxTextBytes"], 65536);
    assert_eq!(inventory["probe"].get("image"), Some(&Value::Null));
    assert!(inventory.get("identity").is_none());
    assert_eq!(
        h.request(&p, token(), request(generation + 1)).await.err(),
        Some(Reason::Stale)
    );
    let mut changed = p.clone();
    changed.agent_version.push('2');
    assert_eq!(
        h.request(&changed, token(), request(generation))
            .await
            .err(),
        Some(Reason::Stale)
    );
    changed = p.clone();
    changed.source.push('2');
    assert_eq!(
        h.request(&changed, token(), request(generation))
            .await
            .err(),
        Some(Reason::Stale)
    );
    changed = p.clone();
    changed.account_generation.push('2');
    assert_eq!(
        h.request(&changed, token(), request(generation))
            .await
            .err(),
        Some(Reason::AccountChanged)
    );
    h.drain().await;
}

#[test]
fn only_send_accepts_attachments_and_the_ipc_limit_still_applies() {
    let mut req = json!({"version":1,"id":token(),"action":"send","run":token(),"generation":1,"text":"","attachments":[{"name":"note","mime":"text/plain","data":"a"}]});
    assert!(parse(req.clone()).is_ok());
    req["action"] = json!("invoke");
    req["revision"] = json!("rev");
    req["entry"] = json!("item");
    assert!(parse(req.clone()).is_err());
    req["action"] = json!("send");
    req.as_object_mut().unwrap().remove("revision");
    req.as_object_mut().unwrap().remove("entry");
    let remaining = 128 * 1024 - req.to_string().len();
    for size in [remaining - 1, remaining, remaining + 1] {
        req["text"] = json!("a".repeat(size));
        assert_eq!(parse(req.clone()).is_ok(), size <= remaining);
    }
}

#[tokio::test]
async fn project_preview_and_send_require_the_same_live_selection() {
    let (h, dir, key) = setup();
    let p = profile();
    let source = dir.path().join("file.txt");
    std::fs::write(&source, "private\nselected\n").unwrap();
    let preview = |run: String, generation| Action::ReadContext {
        run,
        generation,
        path: "file.txt".into(),
        start: Some(2),
        end: None,
    };
    let ticket = inspect(&h, &p, &key).await.unwrap();
    assert_eq!(
        h.request(&p, token(), preview(ticket, 1)).await.err(),
        Some(Reason::Stale)
    );
    let (run, generation) = open(&h, &p, &key).await;
    let id = token();
    let Reply::Context { text } = h
        .request(&p, id.clone(), preview(run.clone(), generation))
        .await
        .unwrap()
    else {
        panic!()
    };
    assert_eq!(text, "selected\n");
    assert!(!h.sessions.lock().await.receipts.contains_key(&id));
    let send = |data: &str| Action::Send {
        run: run.clone(),
        generation,
        text: String::new(),
        attachments: vec![Attachment {
            name: "@file.txt:2".into(),
            mime: "text/plain".into(),
            data: data.into(),
        }],
    };
    std::fs::write(&source, "private\nchanged\n").unwrap();
    assert_eq!(
        h.request(&p, token(), send(&text)).await.err(),
        Some(Reason::ProjectChanged)
    );
    assert!(matches!(
        h.request(&p, token(), send("changed\n")).await,
        Ok(Reply::Accepted { .. })
    ));
    h.drain().await;
}

#[tokio::test]
async fn words_are_checked_against_the_chosen_project_before_an_agent_starts() {
    let (h, dir, project) = setup();
    std::fs::write(dir.path().join("file.txt"), "one\ntwo\n").unwrap();
    let check = |project: String, paths: Vec<String>| Action::CheckFiles { project, paths };
    let words = vec!["types/node".to_owned(), "file.txt".to_owned()];
    let Ok(Reply::Files { present }) = h.files(check(project.clone(), words.clone())).await else {
        panic!()
    };
    assert_eq!(present, [false, true]);
    let Ok(Reply::Context { text }) = h
        .files(Action::PreviewFile {
            project: project.clone(),
            path: "file.txt".into(),
            start: Some(2),
            end: None,
        })
        .await
    else {
        panic!()
    };
    assert_eq!(text, "two\n");
    assert!(h.sessions.lock().await.runs.is_empty());
    assert_eq!(
        h.files(check(token(), words.clone())).await.err(),
        Some(Reason::ProjectChanged)
    );
    assert_eq!(
        h.files(check(project.clone(), vec![String::new(); 65]))
            .await
            .err(),
        Some(Reason::Invalid)
    );
    h.drain().await;
    assert_eq!(
        h.files(check(project, words)).await.err(),
        Some(Reason::Closed)
    );
}

#[tokio::test]
async fn only_a_qualified_current_plan_can_start_one_edited_execution() {
    let (h, _dir, key) = setup();
    let mut p = profile();
    let start = |ticket| Action::Start {
        ticket,
        mode: Mode::Plan,
        trust: true,
        consent: true,
    };
    let t = inspect(&h, &p, &key).await.unwrap();
    assert_eq!(
        h.request(&p, token(), start(t)).await.err(),
        Some(Reason::Unqualified)
    );
    p.items.push("plan".into());
    let t = inspect(&h, &p, &key).await.unwrap();
    let Reply::Started {
        run, generation, ..
    } = h.request(&p, token(), start(t)).await.unwrap()
    else {
        panic!()
    };
    let turn = token();
    h.request(
        &p,
        turn.clone(),
        Action::Send {
            run: run.clone(),
            generation,
            text: "original".into(),
            attachments: vec![],
        },
    )
    .await
    .unwrap();
    snapshot(&h, &p, &run, generation, 2).await;
    let approve = |turn: String| Action::ExecutePlan {
        run: run.clone(),
        generation,
        turn,
        text: "edited".into(),
    };
    assert_eq!(
        h.request(&p, token(), approve(token())).await.err(),
        Some(Reason::Stale)
    );
    let mut others = Vec::new();
    for _ in 0..3 {
        others.push(open(&h, &p, &key).await);
    }
    assert_eq!(
        h.request(&p, token(), approve(turn.clone())).await.err(),
        Some(Reason::Busy)
    );
    let (other, other_generation) = others.pop().unwrap();
    h.request(
        &p,
        token(),
        Action::Close {
            run: other,
            generation: other_generation,
        },
    )
    .await
    .unwrap();
    let id = token();
    let Reply::Started {
        run: next,
        generation: g,
        mode: Mode::Execute,
    } = h
        .request(&p, id.clone(), approve(turn.clone()))
        .await
        .unwrap()
    else {
        panic!()
    };
    assert_ne!(run, next);
    assert_ne!(g, generation);
    assert!(
        matches!(h.request(&p,id.clone(),approve(turn.clone())).await,Ok(Reply::Started{run,..}) if run==next)
    );
    assert_eq!(
        h.request(&p, token(), approve(turn.clone())).await.err(),
        Some(Reason::Stale)
    );
    let events = snapshot(&h, &p, &next, g, 2).await;
    assert_eq!(events.len(), 2);
    assert_eq!(events[0].text, "edited");
    assert_eq!(events[0].turn, id);
    h.drain().await;
    let reopened = Host::default();
    assert_eq!(
        reopened.request(&p, id, approve(turn)).await.err(),
        Some(Reason::Stale)
    );
    assert_eq!(
        reopened
            .request(
                &p,
                token(),
                Action::Reconnect {
                    run: next,
                    generation: g,
                    after: 0
                }
            )
            .await
            .err(),
        Some(Reason::Stale)
    );
}

#[tokio::test]
async fn comparison_preserves_local_bytes_and_rejects_drift_before_a_revision() {
    use std::fs;
    let (h, dir, key) = setup();
    let p = profile();
    let file = dir.path().join("notes.txt");
    fs::write(&file, "local λ\r\n").unwrap();
    fs::write(dir.path().join("original.txt"), "unique").unwrap();
    fs::write(dir.path().join(".hidden"), "excluded").unwrap();
    let (run, generation) = open(&h, &p, &key).await;
    fs::rename(
        dir.path().join("original.txt"),
        dir.path().join("moved.txt"),
    )
    .unwrap();
    fs::write(&file, "changed\r\n").unwrap();
    fs::write(dir.path().join(".hidden"), "still excluded").unwrap();
    let review = || Action::Review {
        run: run.clone(),
        generation,
        turn: None,
    };
    let Reply::Review {
        version,
        changes,
        incomplete,
        ..
    } = h.request(&p, token(), review()).await.unwrap()
    else {
        panic!()
    };
    assert!(incomplete);
    assert_eq!(changes.len(), 2);
    assert_eq!(changes[0].previous_path.as_deref(), Some("original.txt"));
    assert_eq!(changes[1].before.as_deref(), Some("local λ\r\n"));
    assert_eq!(changes[1].after.as_deref(), Some("changed\r\n"));
    let revision = |version| Action::RequestRevision {
        run: run.clone(),
        generation,
        turn: None,
        version,
        path: "notes.txt".into(),
        line: 1,
        side: "after".into(),
        text: "Revise this line".into(),
    };
    fs::write(&file, "external").unwrap();
    assert_eq!(
        h.request(&p, token(), revision(version)).await.err(),
        Some(Reason::Stale)
    );
    let Reply::Review { drift, .. } = h.request(&p, token(), review()).await.unwrap() else {
        panic!()
    };
    assert!(drift);
    let Reply::Review { version, drift, .. } = h.request(&p, token(), review()).await.unwrap()
    else {
        panic!()
    };
    assert!(!drift);
    let id = token();
    h.request(&p, id.clone(), revision(version.clone()))
        .await
        .unwrap();
    h.request(&p, id.clone(), revision(version)).await.unwrap();
    let events = snapshot(&h, &p, &run, generation, 2).await;
    assert_eq!(events.len(), 2);
    assert!(events[0].text.ends_with("\nRevise this line"));
    assert!(!events[0].text.contains("external"));
    assert_eq!(fs::read(&file).unwrap(), b"external");
    h.drain().await;
}

#[tokio::test]
async fn cancelled_turn_has_a_local_comparison_even_without_a_tool_result() {
    let (h, dir, key) = setup();
    let p = profile();
    let (run, generation) = open(&h, &p, &key).await;
    let turn = token();
    h.request(
        &p,
        turn.clone(),
        Action::Send {
            run: run.clone(),
            generation,
            text: "wait".into(),
            attachments: vec![],
        },
    )
    .await
    .unwrap();
    std::fs::write(dir.path().join("partial.txt"), "incomplete").unwrap();
    h.request(
        &p,
        token(),
        Action::Cancel {
            run: run.clone(),
            generation,
            turn: turn.clone(),
        },
    )
    .await
    .unwrap();
    let events = snapshot(&h, &p, &run, generation, 1).await;
    assert_eq!(events[0].kind, Kind::Cancelled);
    timeout(Duration::from_secs(5), async {
        loop {
            match h
                .request(
                    &p,
                    token(),
                    Action::Review {
                        run: run.clone(),
                        generation,
                        turn: Some(turn.clone()),
                    },
                )
                .await
            {
                Ok(Reply::Review { changes, .. }) => {
                    assert_eq!(changes.len(), 1);
                    assert_eq!(changes[0].status, "created");
                    assert_eq!(changes[0].after.as_deref(), Some("incomplete"));
                    break;
                }
                Err(Reason::Busy) => tokio::time::sleep(Duration::from_millis(10)).await,
                _ => panic!(),
            }
        }
    })
    .await
    .unwrap();
    h.drain().await;
}
