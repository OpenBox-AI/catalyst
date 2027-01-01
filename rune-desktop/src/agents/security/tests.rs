use super::*;
use serde_json::json;

fn report() -> Value {
    serde_json::from_str(include_str!(
        "../../../../desktop/src/cli/__fixtures__/scan__findings.json.golden"
    ))
    .unwrap()
}

#[test]
fn finding_groups_keep_shared_paths_and_distinct_legacy_locations() {
    let mut r = report();
    let mut f = r["findings"][0].clone();
    let mut second = f.clone();
    second["locations"][0]["provider"] = json!("muse");
    let mut third = second.clone();
    third["locations"][0]["selector"] = json!("next");
    let cases = [f.clone(), second.clone(), third.clone()];
    let grouped = groups(&cases);
    assert_eq!(grouped.len(), 1);
    assert_eq!(grouped[0].occurrences.len(), 2);
    assert_eq!(grouped[0].occurrences[0].providers.len(), 2);
    f["locations"][0]["path"] = Value::Null;
    second["locations"][0]["path"] = Value::Null;
    let legacy = [f, second];
    assert_eq!(groups(&legacy)[0].occurrences.len(), 2);
    r["findings"][0]["severity"] = json!("critical");
    let both = [third, r["findings"][0].clone()];
    assert_eq!(groups(&both)[0].finding["severity"], "critical");
}

#[test]
fn old_or_failed_results_never_clear_current_evidence() {
    let mut s = Desktop::default();
    s.scope = crate::startup::Route::Ready;
    s.nav.go(Section::Agents);
    let mut fresh = report();
    fresh["run"] = json!(12);
    let mut older = fresh.clone();
    older["run"] = json!(11);
    accept(&mut s, Ok(fresh.clone()));
    accept(&mut s, Ok(older));
    assert_eq!(s.last_scan, Some(fresh.clone()));
    accept(&mut s, Err(Failure::Failed));
    assert!(s.scan.stale());
    assert_eq!(s.last_scan, Some(fresh));
    assert_eq!(s.docs["scan"]["run"], 12);
}

#[test]
fn a_check_that_had_to_end_says_so() {
    let mut state = State::default();
    state.stop();
    assert!(!state.failed(), "nothing ran");
    state.pending = Some(Pending::Recording {
        due: None,
        result: Err(Failure::Failed),
    });
    state.stop();
    assert!(!state.running() && state.failed());
}

#[test]
fn scan_choices_have_exact_read_only_receiving_contracts() {
    for (mode, flags) in [
        (Mode::Standard, vec![]),
        (Mode::Deep, vec!["--with-semgrep"]),
        (Mode::Model, vec!["--with-checker"]),
    ] {
        let args = mode
            .args()
            .iter()
            .map(|a| a.to_string())
            .collect::<Vec<_>>();
        let command = rune_argv::validate(&args).unwrap();
        assert_eq!(command.argv, [vec!["scan", "--json"], flags].concat());
        assert!(!command.mutating);
        let mut app = Desktop::default();
        app.nav.go(Section::Agents);
        app.scope = crate::startup::Route::Restored;
        start(&mut app, mode);
        assert!(!app.scan.running());
    }
}

#[test]
#[ignore = "requires the recorded browser protection commands"]
fn browser_checks_are_single_flight_and_review_is_bound_to_one_run() {
    let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
    for mut s in [
        crate::fixtures::open(&root).unwrap(),
        crate::fixtures::simulator(&root).unwrap(),
    ] {
        s.go(Section::Agents);
        start(&mut s, Mode::Standard);
        start(&mut s, Mode::Deep);
        assert_eq!(s.scan.mode, Mode::Standard);
        assert!(s.scan.running());
        assert!(!s.loading && s.docs.contains_key("status"));
        s.go(Section::Activity);
        let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
        rt.frame(0.);
        let tick = |rt: &mut rune::Runtime<Desktop>, time| {
            rt.update(|s, tx| {
                crate::poll(s, time, tx);
            });
            rt.frame(0.);
        };
        tick(&mut rt, 1.);
        tick(&mut rt, 2.);
        rt.state.go(Section::Agents);
        let doc = rt.state.last_scan.clone().unwrap();
        let findings = groups(list(&doc["findings"]));
        let key = findings[0].key.clone();
        mark(&mut rt.state, &key);
        assert!(rt.state.scan.reviewed.contains(&key));
        rt.state.go(Section::Activity);
        rt.state.go(Section::Agents);
        assert!(rt.state.scan.reviewed.contains(&key));
        for (i, mode) in [Mode::Deep, Mode::Model, Mode::Standard]
            .into_iter()
            .enumerate()
        {
            start(&mut rt.state, mode);
            assert!(rt.state.scan.reviewed.is_empty());
            tick(&mut rt, 3. + i as f64 * 2.);
            tick(&mut rt, 4. + i as f64 * 2.);
            assert_eq!(rt.state.scan.stale(), mode != Mode::Standard);
            assert_eq!(rt.state.last_scan.as_ref(), Some(&doc));
            mark(&mut rt.state, &key);
            assert_eq!(
                rt.state.scan.reviewed.contains(&key),
                mode == Mode::Standard
            );
        }
    }
}

#[test]
fn recovery_while_scanning_invalidates_an_in_flight_page_read() {
    let mut s = Desktop::default();
    s.scope = Route::Ready;
    s.nav.go(Section::Agents);
    let generation = s.generation;
    let cancel = Arc::new(AtomicBool::new(false));
    s.cancel = cancel.clone();
    s.scan.pending = Some(Pending::Native(Native {
        cancel: Arc::new(AtomicBool::new(false)),
        worker: Some(std::thread::spawn(|| Err(Route::BackupRecovery))),
    }));
    let mut rt = rune::Runtime::new(s, crate::view, (960., 680.), rune::Env::new(false, 1.));
    let end = std::time::Instant::now() + Duration::from_secs(3);
    while rt.state.scan.running() {
        rt.update(|s, tx| {
            poll(s, 1., tx);
        });
        assert!(std::time::Instant::now() < end);
        std::thread::yield_now();
    }
    assert_eq!(rt.state.scope, Route::BackupRecovery);
    rt.state.accept(
        generation,
        Ok(crate::Documents::from([("status", json!({"old":true}))])),
    );
    assert!(rt.state.docs.is_empty() && rt.state.status.is_null());
    assert!(cancel.load(Ordering::Acquire));
}

#[test]
fn every_finished_check_is_counted_and_a_failed_one_is_not() {
    let host = Arc::new(crate::owner::tests::Scripted::default());
    let mut s = Desktop::default();
    s.scope = Route::Ready;
    s.owner = crate::owner::State::with(host.clone());
    accept(&mut s, Err(Failure::Failed));
    accept(&mut s, Ok(json!({"schema_version":1})));
    assert!(host.usage.lock().unwrap().is_empty());
    accept(&mut s, Ok(report()));
    let counted = json!({"name":"protection_scan_completed","props":{}});
    assert_eq!(*host.usage.lock().unwrap(), [counted]);
}
