use super::*;
use std::io::{self, Write};

const DEADLINE: Duration = Duration::from_secs(5);

fn fixture(name: &str) -> Command {
    let mut command = crate::no_console::command(std::env::current_exe().unwrap());
    command.args([
        "--exact",
        &format!("workspace::process::tests::{name}"),
        "--nocapture",
        "--ignored",
    ]);
    command
}

#[test]
#[ignore = "private subprocess fixture"]
fn worker() {
    let mut mode = String::new();
    io::stdin().read_line(&mut mode).unwrap();
    let mut out = io::stdout();
    if mode.trim() == "tree" {
        let mut descendant = fixture("hold").spawn().unwrap();
        descendant.wait().unwrap();
        return;
    }
    writeln!(out, "\nready").unwrap();
    match mode.trim() {
        "invalid" => writeln!(out, "{{broken").unwrap(),
        "oversize" => out.write_all(&vec![b'x'; MAX_FRAME + 1]).unwrap(),
        "disconnect" => out.write_all(b"{").unwrap(),
        "echo" => {
            let mut line = String::new();
            io::stdin().read_line(&mut line).unwrap();
            write!(out, "{line}").unwrap();
        }
        "split" => {
            out.write_all(b"{").unwrap();
            out.flush().unwrap();
            io::stdin().read_line(&mut String::new()).unwrap();
            writeln!(out, "}}").unwrap();
        }
        _ => panic!("unexpected worker"),
    }
    out.flush().unwrap();
    std::process::exit(0);
}

#[test]
#[ignore = "private subprocess fixture"]
fn hold() {
    println!("\nready");
    std::thread::sleep(Duration::from_secs(15));
}

#[test]
#[ignore = "private subprocess fixture"]
fn help_worker() {
    assert_eq!(io::stdin().read_line(&mut String::new()).unwrap(), 0);
    println!("Usage: codex app-server");
    match std::env::var("OPENBOX_TEST_HELP").unwrap().as_str() {
        "failed" => std::process::exit(1),
        "oversize" => io::stdout().write_all(&vec![b'x'; 65537]).unwrap(),
        "success" => (),
        _ => panic!("unexpected help worker"),
    }
}

#[tokio::test]
async fn help_requires_success_and_bounded_output_without_input() {
    for mode in ["failed", "oversize", "success"] {
        let mut cmd = fixture("help_worker");
        cmd.env("OPENBOX_TEST_HELP", mode);
        let output = Process::help_output(cmd).await;
        assert_eq!(output.is_ok(), mode == "success");
    }
}

async fn start(mode: &str) -> Process {
    let mut process = Process::spawn(fixture("worker")).await.unwrap();
    // Skip the Rust test harness banner, including the descendant's for tree.
    timeout(DEADLINE, async {
        process
            .child
            .stdin
            .as_mut()
            .unwrap()
            .write_all(format!("{mode}\n").as_bytes())
            .await
            .unwrap();
        let mut line = String::new();
        loop {
            line.clear();
            assert_ne!(process.stdout.read_line(&mut line).await.unwrap(), 0);
            if line.trim() == "ready" {
                return;
            }
        }
    })
    .await
    .unwrap();
    process
}

#[tokio::test]
async fn rejects_corrupt_oversized_and_unterminated_frames() {
    for mode in ["invalid", "oversize", "disconnect"] {
        let mut process = start(mode).await;
        assert!(timeout(DEADLINE, process.read()).await.unwrap().is_err());
        process.stop().await;
    }
}

#[tokio::test]
async fn sends_exactly_one_json_line() {
    let mut process = start("echo").await;
    assert!(process.send(b"{}\n{}").await.is_err());
    assert!(process.send(&vec![b'x'; MAX_FRAME + 1]).await.is_err());
    let frame = br#"{"turn":42}"#;
    process.send(frame).await.unwrap();
    assert_eq!(
        timeout(DEADLINE, process.read()).await.unwrap().unwrap(),
        frame
    );
    assert!(timeout(DEADLINE, process.read()).await.unwrap().is_err());
    process.stop().await;
}

#[tokio::test]
async fn cancelled_read_preserves_partial_frame() {
    let mut process = start("split").await;
    timeout(DEADLINE, process.stdout.fill_buf())
        .await
        .unwrap()
        .unwrap();
    tokio::select! {
        biased;
        _ = process.read() => panic!("frame should be incomplete"),
        _ = std::future::ready(()) => {}
    }
    assert_eq!(process.partial, b"{");
    process.send(b"{}").await.unwrap();
    assert_eq!(
        timeout(DEADLINE, process.read()).await.unwrap().unwrap(),
        b"{}"
    );
    process.stop().await;
}

#[tokio::test]
async fn stop_closes_descendant_owned_pipe() {
    let mut process = start("tree").await;
    process.stop().await;
    assert!(process.child.id().is_none());
    // The grandchild wrote the ready marker and still owns a pipe writer.
    // Killing just the direct child would leave this read blocked.
    assert!(timeout(DEADLINE, process.stdout.fill_buf())
        .await
        .unwrap()
        .unwrap()
        .is_empty());
}

#[test]
fn encoded_frame_budget_includes_json_and_multibyte_content() {
    let mut frame = serde_json::to_vec(&serde_json::json!({"text": "📷"})).unwrap();
    frame.resize(MAX_FRAME - 1, b' ');
    assert!(valid(&frame));
    frame.push(b' ');
    assert!(valid(&frame));
    frame.push(b' ');
    assert!(!valid(&frame));
}
