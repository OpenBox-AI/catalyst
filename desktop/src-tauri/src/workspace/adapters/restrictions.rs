use super::*;

fn candidate(provider: Provider) -> Session {
    let mut session = Session::new(provider, "/demo", None);
    session.restrict().unwrap();
    session.codec.init().unwrap();
    session
}

fn receive(session: &mut Session, frame: Value) -> Result<Vec<Value>, Reason> {
    let (writes, events) = session.receive(&serde_json::to_vec(&frame).unwrap())?;
    assert!(events.is_empty());
    Ok(writes)
}

#[test]
fn restrictions_apply_only_before_a_fresh_start() {
    for provider in [Provider::ClaudeCode, Provider::Codex, Provider::Muse] {
        let mut resume = Session::new(provider, "/demo", Some("old"));
        assert_eq!(resume.restrict(), Err(Reason::Stale));
        let mut s = candidate(provider);
        assert_eq!(s.restrict(), Err(Reason::Stale));
        for body in [
            json!({"type":"send","text":"hello"}),
            json!({"type":"permission","allow":true,"actionId":"a"}),
            json!({"type":"reload"}),
        ] {
            assert_eq!(s.encode(&body).err(), Some(Reason::Unqualified));
        }
    }
}

#[test]
fn claude_preserves_hook_settings_and_never_uses_a_prompt_to_probe_tools() {
    let mut s = candidate(Provider::ClaudeCode);
    let args = s.args();
    for flag in [
        "--strict-mcp-config",
        "--disable-slash-commands",
        "Read,Grep,Glob",
        "dontAsk",
        "--permission-prompts",
        "none",
    ] {
        assert!(args.iter().any(|a| a == flag));
    }
    assert!(!args
        .iter()
        .any(|a| matches!(a.as_str(), "--restricted" | "--bare" | "--safe-mode")));
    let response = json!({"type":"control_response","response":{"request_id":"init","subtype":"success","response":{"commands":[]}}});
    assert_eq!(receive(&mut s, response).err(), Some(Reason::Unqualified));
    assert!(s.thread.is_none());
}

#[test]
fn muse_deny_unmatched_is_insufficient_to_prove_read_only() {
    let mut s = candidate(Provider::Muse);
    assert!(s.args().contains(&"--disable-shell".into()));
    assert!(s.args().contains(&"--disable-write".into()));
    receive(
        &mut s,
        json!({"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}),
    )
    .unwrap();
    let writes=receive(&mut s,json!({"jsonrpc":"2.0","id":2,"result":{"sessionId":"s","modes":{"availableModes":[{"id":"denyUnmatched"}]}}})).unwrap();
    assert_eq!(writes[0]["method"], "session/set_mode");
    assert_eq!(writes[0]["params"]["modeId"], "denyUnmatched");
    assert_eq!(
        receive(&mut s, json!({"jsonrpc":"2.0","id":3,"result":{}})).err(),
        Some(Reason::Unqualified)
    );
    assert!(s.thread.is_none());
}

fn codex_start() -> (Session, Value) {
    let mut s = candidate(Provider::Codex);
    receive(&mut s, json!({"id":1,"result":{"userAgent":"codex"}})).unwrap();
    let frames = receive(
        &mut s,
        json!({"id":2,"result":{"account":{"type":"chatgpt"}}}),
    )
    .unwrap();
    assert_eq!(frames[0]["params"]["approvalPolicy"], "never");
    assert_eq!(frames[0]["params"]["sandbox"], "read-only");
    (
        s,
        json!({"id":3,"result":{"thread":{"id":"t","cwd":"/demo"},"cwd":"/demo","modelProvider":"openai","sandbox":{"type":"readOnly","networkAccess":false},"approvalPolicy":"never","approvalsReviewer":"user"}}),
    )
}

#[test]
fn codex_requires_explicit_denials_and_empty_thread_mcp_inventory() {
    for (field, value) in [
        ("approvalPolicy", json!("on-request")),
        ("sandbox", json!({"type":"readOnly"})),
        ("sandbox", json!({"type":"readOnly","networkAccess":true})),
        (
            "sandbox",
            json!({"type":"workspaceWrite","networkAccess":false}),
        ),
    ] {
        let (mut s, mut reply) = codex_start();
        reply["result"][field] = value;
        assert_eq!(receive(&mut s, reply).err(), Some(Reason::Unqualified));
        assert!(s.thread.is_none());
    }
    for result in [
        json!({}),
        json!({"data":[{}]}),
        json!({"data":[],"nextCursor":"next"}),
    ] {
        let (mut s, reply) = codex_start();
        let frames = receive(&mut s, reply).unwrap();
        assert_eq!(frames[0]["method"], "mcpServerStatus/list");
        assert_eq!(frames[0]["params"]["threadId"], "t");
        assert_eq!(
            receive(&mut s, json!({"id":4,"result":result})).err(),
            Some(Reason::Unqualified)
        );
        assert!(s.thread.is_none());
    }
    let (mut s, reply) = codex_start();
    receive(&mut s, reply).unwrap();
    receive(&mut s, json!({"id":4,"result":{"data":[]}})).unwrap();
    assert_eq!(s.confirmed_thread(), Some("t"));
    assert_eq!(s.probe().on_request, Some(false));
    for body in [
        json!({"type":"send","text":"/compact"}),
        json!({"type":"send","text":"run","entry":"s"}),
        json!({"type":"permission","allow":true}),
    ] {
        assert_eq!(s.encode(&body).err(), Some(Reason::Unqualified));
    }
    s.encode(&json!({"type":"send","text":"explain"})).unwrap();
    for method in [
        "item/fileChange/requestApproval",
        "item/commandExecution/requestApproval",
    ] {
        let frames = receive(&mut s, json!({"id":8,"method":method,"params":{}})).unwrap();
        assert_eq!(frames[0]["result"]["decision"], "decline");
    }
    assert_eq!(
        receive(
            &mut s,
            json!({"method":"mcpServer/startupStatus/updated","params":{}})
        )
        .err(),
        Some(Reason::Unqualified)
    );
}
