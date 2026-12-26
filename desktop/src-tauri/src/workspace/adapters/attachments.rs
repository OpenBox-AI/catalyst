//! Exercise the same session entry point and JSON encoding as the native writer.
use super::*;
use crate::workspace::process::MAX_FRAME;

const PNG: &str =
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=";
const PROVIDERS: [Provider; 3] = [Provider::ClaudeCode, Provider::Codex, Provider::Muse];

fn ready(provider: Provider, image: Option<bool>) -> Session {
    let mut session = Session::new(provider, "/demo", None);
    session.codec.init().unwrap();
    let responses = match provider {
        Provider::ClaudeCode => vec![json!({"type":"control_response","response":{
            "request_id":"init","subtype":"success","response":{}}})],
        Provider::Codex => vec![
            json!({"id":1,"result":{"userAgent":"codex"}}),
            json!({"id":2,"result":{"account":{"type":"chatgpt"}}}),
            json!({"id":3,"result":{"thread":{"cwd":"/demo","id":"t"},"cwd":"/demo",
                "modelProvider":"openai","approvalPolicy":"on-request","approvalsReviewer":"user",
                "sandbox":{"type":"readOnly"}}}),
        ],
        Provider::Muse => vec![
            json!({"id":1,"jsonrpc":"2.0","result":{"protocolVersion":1,
                "agentCapabilities":{"promptCapabilities":{"image":image}}}}),
            json!({"jsonrpc":"2.0","id":2,"result":{"sessionId":"t"}}),
        ],
    };
    for response in responses {
        session
            .receive(&serde_json::to_vec(&response).unwrap())
            .unwrap();
    }
    session
}

fn image_turn() -> Value {
    json!({"type":"send","text":"","attachments":[
        {"name":"frame-02.5.png","mime":"image/png","data":PNG}]})
}

#[test]
fn ordered_mixed_and_image_only_requests_match_provider_wire() {
    for provider in PROVIDERS {
        for mixed in [false, true] {
            let mut session = ready(provider, Some(true));
            let mut body = image_turn();
            let mut blocks = Vec::new();
            if mixed {
                body["text"] = json!(" Inspect\n");
                blocks.push(json!({"type":"text","text":" Inspect\n"}));
            }
            blocks.push(json!({"type":"text","text":"Attachment: frame-02.5.png\n"}));
            blocks.push(match provider {
                Provider::ClaudeCode => json!({"type":"image","source":{"type":"base64","media_type":"image/png","data":PNG}}),
                Provider::Codex => json!({"type":"image","url":format!("data:image/png;base64,{PNG}")}),
                Provider::Muse => json!({"type":"image","mimeType":"image/png","data":PNG}),
            });
            if mixed {
                body["attachments"]
                    .as_array_mut()
                    .unwrap()
                    .push(json!({"name":"log.txt","mime":"text/plain","data":"a\nb"}));
                blocks.push(json!({"type":"text","text":"Attachment: log.txt\na\nb"}));
            }
            let expected = match provider {
                Provider::ClaudeCode => json!({"type":"user","session_id":session.thread,
                    "parent_tool_use_id":null,"message":{"role":"user","content":blocks}}),
                Provider::Codex => {
                    json!({"id":5,"method":"turn/start","params":{"threadId":"t","input":blocks}})
                }
                Provider::Muse => json!({"id":4,"jsonrpc":"2.0","method":"session/prompt",
                    "params":{"sessionId":"t","prompt":blocks}}),
            };
            let frames = session.encode(&body).unwrap();
            assert_eq!(frames.len(), 1);
            assert_eq!(
                frames[0].to_string().as_bytes(),
                expected.to_string().as_bytes()
            );
        }
    }
}

#[test]
fn unsupported_attachments_cannot_fall_back_to_an_ordinary_send() {
    for image in [None, Some(false)] {
        let mut session = ready(Provider::Muse, image);
        let mut body = image_turn();
        body["text"] = json!("Do not send alone");
        assert_eq!(session.encode(&body), Err(Reason::Unavailable));
        body["attachments"][0] = json!({"name":"log.txt","mime":"text/plain","data":"hello"});
        assert!(session.encode(&body).is_ok());
    }
    for provider in PROVIDERS {
        let mut session = ready(provider, Some(true));
        let mut body = image_turn();
        body["entry"] = json!("skill");
        assert_eq!(session.encode(&body), Err(Reason::Invalid));
        body["entry"] = Value::Null;
        body["attachments"][0]["mime"] = json!("video/mp4");
        assert_eq!(session.encode(&body), Err(Reason::Invalid));
        assert!(session.encode(&image_turn()).is_ok());
    }
}

#[test]
fn exact_encoded_limit_includes_labels_and_json_escaping_before_turn_reservation() {
    for provider in PROVIDERS {
        let mut body = json!({"type":"send","text":"\\\n","attachments":[
            {"name":"log.txt","mime":"text/plain","data":"x"}]});
        let overhead = ready(provider, None).encode(&body).unwrap()[0]
            .to_string()
            .len()
            - 1;
        for size in [MAX_FRAME - 1, MAX_FRAME, MAX_FRAME + 1] {
            let mut session = ready(provider, None);
            body["attachments"][0]["data"] = json!("x".repeat(size - overhead));
            let result = session.encode(&body);
            if size > MAX_FRAME {
                assert_eq!(result, Err(Reason::Invalid));
                assert!(session
                    .encode(&json!({"type":"send","text":"retry"}))
                    .is_ok());
            } else {
                assert_eq!(result.unwrap()[0].to_string().len(), size);
            }
        }
    }
}
