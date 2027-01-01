use super::*;
use crate::runtime::Failure;
use serde_json::json;

const DRY: &str =
    include_str!("../../../desktop/src/cli/__fixtures__/restore__dry-run.json.golden");
const DONE: &str =
    include_str!("../../../desktop/src/cli/__fixtures__/restore__restored.json.golden");

fn doc(raw: &str) -> Value {
    serde_json::from_str(raw).unwrap()
}
fn ready() -> Desktop {
    let mut s = Desktop::default();
    s.go(crate::Section::Workspace);
    s.scope = crate::startup::Route::Ready;
    s.loading = false;
    s.changes.script = Some(Default::default());
    s
}
fn sent(s: &Desktop) -> Vec<String> {
    let script = s.changes.script.as_ref().unwrap();
    script.sent.iter().map(|c| c.argv.join(" ")).collect()
}
fn words(s: Desktop) -> (Desktop, String) {
    fn page(s: &Desktop, _: &mut rune::Cx<Desktop>) -> El {
        let k = crate::theme::kit(false);
        let mut layers = Vec::new();
        overlay(s, Palette::new(false), &k, &mut layers);
        el().w_full().h_full().children(layers)
    }
    let mut rt = rune::Runtime::new(
        s,
        page as fn(&Desktop, &mut rune::Cx<Desktop>) -> El,
        (1000., 900.),
        rune::Env::new(false, 1.),
    );
    rt.frame(0.);
    let words = rt
        .elements()
        .iter()
        .map(|e| {
            format!(
                "{} {}\n",
                e.label.as_deref().unwrap_or(""),
                e.text.as_deref().unwrap_or("")
            )
        })
        .collect();
    (rt.state, words)
}

#[test]
fn it_shows_what_would_come_back_before_anything_is_written() {
    let mut s = ready();
    open(&mut s, "3fa9c1d2b4e6", None);
    assert_eq!(sent(&s), ["restore --json --dry-run 3fa9c1d2b4e6"]);
    restore(&mut s);
    assert_eq!(sent(&s).len(), 1, "nothing is restored before the preview");
    s.answer(Ok(doc(DRY)));
    let (mut s, shown) = words(s);
    for line in [
        "Would be put back (1)",
        "Changed since the command (1)",
        "Restore 1 file",
        "Catalyst saved 2 files before the command ran.",
    ] {
        assert!(shown.contains(line), "{line} in {shown}");
    }
    restore(&mut s);
    assert_eq!(sent(&s)[1], "restore --json 3fa9c1d2b4e6");
    close(&mut s);
    assert!(
        s.workspace.restore.is_some(),
        "it cannot close while writing"
    );
    s.answer(Ok(doc(DONE)));
    let (mut s, shown) = words(s);
    assert!(shown.contains("Put back 1 file."), "{shown}");
    assert!(shown.contains("1 file changed since the command and was left alone."));
    close(&mut s);
    assert!(s.workspace.restore.is_none());
}

#[test]
fn replacing_changed_files_names_exactly_the_ones_that_were_shown() {
    let mut s = ready();
    open(&mut s, "3fa9c1d2b4e6", Some((1, 2)));
    s.answer(Ok(doc(DRY)));
    s.workspace.restore.as_mut().unwrap().overwrite = true;
    restore(&mut s);
    let digest = doc(DRY)["conflicts_digest"].as_str().unwrap().to_owned();
    assert!(sent(&s)[1].contains("--overwrite-changed"));
    assert!(sent(&s)[1].contains(&digest));

    // Another file changed meanwhile: nothing was written, so ask again.
    let mut stale = doc(DONE);
    stale["result"]["stale_preview"] = json!(true);
    s.answer(Ok(stale));
    let open = s.workspace.restore.as_ref().unwrap();
    assert!(open.stale && !open.overwrite && open.done.is_none());
    let (_, shown) = words(s);
    assert!(shown.contains("so nothing was written. Check this list and choose again."));
    assert!(shown.contains("Restore saved files (1 of 2)"));
}

#[test]
fn a_refusal_or_an_answer_it_cannot_read_is_said_in_the_dialog() {
    let mut s = ready();
    open(&mut s, "3fa9c1d2b4e6", None);
    s.answer(Err(Failure::new("not_found", "no such snapshot")));
    let (mut s, shown) = words(s);
    assert!(shown.contains("Could not check this snapshot"));
    close(&mut s);

    open(&mut s, "3fa9c1d2b4e6", None);
    let mut odd = doc(DRY);
    odd["plan"][0]["action"] = json!("overwrite");
    s.answer(Ok(odd));
    let open = s.workspace.restore.as_ref().unwrap();
    assert!(open.preview.is_none());
    assert_eq!(open.error.as_deref(), Some(OUTDATED));
}

#[test]
fn nothing_is_restored_from_a_restored_history_or_before_setup() {
    for scope in [
        crate::startup::Route::Restored,
        crate::startup::Route::Setup,
        crate::startup::Route::Unknown,
    ] {
        let mut s = ready();
        s.scope = scope;
        open(&mut s, "3fa9c1d2b4e6", None);
        assert!(s.workspace.restore.is_none() && sent(&s).is_empty());
    }
}
