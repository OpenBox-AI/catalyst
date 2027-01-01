//! Keep the period and sequence that produced the accepted task list.
//! Only the page, search and selected receipt can change within that snapshot.
use crate::{
    Desktop,
    data::{Filters, Query},
};
use serde_json::Value;

#[derive(PartialEq)]
struct Selection {
    page: u64,
    size: usize,
    search: String,
    item: Option<String>,
}

impl From<&Filters> for Selection {
    fn from(f: &Filters) -> Self {
        Self {
            page: f.page.max(1),
            size: f.cost_size,
            search: f.search.clone(),
            item: f.cost_item.clone(),
        }
    }
}

pub(super) struct Snapshot {
    period: usize,
    // Base CLI input, including the absolute local calendar boundaries.
    base: Value,
    selection: Selection,
    // Kept while the worker replaces cancelled searches, when docs is empty.
    accepted: Option<Value>,
}

/// Another page is shown. Costs starts with the same figures when it opens
/// again for the same period.
pub(crate) fn leave(s: &mut Desktop) {
    s.shown.leave_figures(&s.docs);
    s.costs.shown.clear();
    s.costs.search_due = None;
    s.costs.model_due = None;
}
pub fn invalidate(s: &mut Desktop) {
    s.costs.snapshot = None;
}

impl Snapshot {
    fn same_scope(&self, period: usize, query: &Value) -> bool {
        if self.period != period {
            return false;
        }
        let mut next = query.clone();
        if period != 3 {
            // Midnight changes freshly computed preset bounds, not the scope
            // of a page requested from the previous visible task list.
            next["start"] = self.base["start"].clone();
            next["end"] = self.base["end"].clone();
        }
        self.base == next
    }
}

fn body(q: &Query) -> Option<Value> {
    let value: Value = serde_json::from_str(q.input.as_deref()?).ok()?;
    value.is_object().then_some(value)
}

/// Called before the host clears accepted documents and sends the next job.
/// A new summary stays in the queue unless we have a validated replacement.
pub fn prepare(s: &mut Desktop, queries: &mut Vec<Query>) -> Option<Value> {
    if s.docs.contains_key("items") && s.docs.contains_key("summary") {
        s.costs.shown = s.docs.clone();
    } else if s.costs.shown.is_empty() {
        s.costs.shown = s.shown.figures(queries).unwrap_or_default();
    }
    let old = s.costs.snapshot.take();
    let base = body(queries.iter().find(|q| q.name == "summary")?)?;
    let period = s.filters.period;
    let selection = Selection::from(&s.filters);
    let mut next = Snapshot {
        period,
        base,
        selection,
        accepted: None,
    };
    if let Some(previous) = old
        && previous.same_scope(period, &next.base)
        && previous.selection != next.selection
    {
        let accepted = match s.docs.get("summary") {
            Some(summary)
                if summary["kind"] == "summary"
                    && summary["data"]["sequence"].is_u64()
                    && s.docs.get("items").is_some_and(|items| {
                        items["data"]["sequence"] == summary["data"]["sequence"]
                    }) =>
            {
                Some(summary.clone())
            }
            Some(_) => None,
            None => previous.accepted,
        };
        if accepted.is_some() {
            for q in queries
                .iter_mut()
                .filter(|q| matches!(q.name, "items" | "task_total"))
            {
                let mut input = body(q)?;
                input["start"] = previous.base["start"].clone();
                input["end"] = previous.base["end"].clone();
                q.input = Some(input.to_string());
            }
            queries.retain(|q| q.name != "summary");
            next.base = previous.base;
            next.accepted = accepted;
        }
    }
    let result = next.accepted.clone();
    s.costs.snapshot = Some(next);
    result
}

pub(super) fn close_receipt(s: &mut Desktop) {
    s.filters.cost_item = None;
    if let Some(snapshot) = &mut s.costs.snapshot {
        snapshot.selection.item = None;
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{Section, data};
    use serde_json::json;

    fn input(queries: &[Query], name: &str) -> Value {
        let q = queries.iter().find(|q| q.name == name).unwrap();
        serde_json::from_str(q.input.as_deref().unwrap()).unwrap()
    }

    fn initial() -> Desktop {
        let mut s = Desktop::default();
        s.nav.go(Section::Costs);
        s.filters.period = 1;
        let mut queries = data::queries(Section::Costs, &s.filters);
        let mut original = input(&queries, "summary");
        original["start"] = json!("2026-12-20T17:00:00Z");
        original["end"] = json!("2026-12-24T17:00:00Z");
        for q in &mut queries {
            let mut body = input(std::slice::from_ref(q), q.name);
            body["start"] = original["start"].clone();
            body["end"] = original["end"].clone();
            q.input = Some(body.to_string());
        }
        assert!(prepare(&mut s, &mut queries).is_none());
        assert_eq!(queries[0].name, "summary");
        s.docs.insert(
            "summary",
            json!({"kind":"summary","schema_version":1,"data":{"sequence":42}}),
        );
        s.docs.insert(
            "items",
            json!({"kind":"items","schema_version":1,"data":{"sequence":42}}),
        );
        s
    }

    #[test]
    fn pages_keep_the_original_calendar_range_and_sequence() {
        let mut s = initial();
        s.filters.page = 3;
        let mut q = data::queries(Section::Costs, &s.filters);
        assert_eq!(prepare(&mut s, &mut q).unwrap()["data"]["sequence"], 42);
        assert_eq!(q.len(), 1);
        assert_eq!(input(&q, "items")["start"], "2026-12-20T17:00:00Z");
        assert_eq!(input(&q, "items")["end"], "2026-12-24T17:00:00Z");
        assert_eq!(input(&q, "items")["offset"], 20);
    }

    #[test]
    fn overlapping_search_and_receipt_keep_bounds_without_changing_receipt_scope() {
        let mut s = initial();
        for text in ["I", "Invoice"] {
            s.filters.search = text.into();
            let mut q = data::queries(Section::Costs, &s.filters);
            assert!(prepare(&mut s, &mut q).is_some());
            s.docs.clear();
            assert_eq!(input(&q, "items")["text"], text.to_lowercase());
            assert_eq!(input(&q, "task_total")["end"], "2026-12-24T17:00:00Z");
            assert!(input(&q, "task_total").get("text").is_none());
        }
        s.filters.cost_item = Some("work-one".into());
        let mut q = data::queries(Section::Costs, &s.filters);
        assert_eq!(prepare(&mut s, &mut q).unwrap()["data"]["sequence"], 42);
        assert_eq!(
            input(&q, "receipt"),
            json!({"work_item_id":"work-one","limit":20})
        );
        assert!(q.iter().all(|q| q.name != "summary"));
    }

    #[test]
    fn explicit_reload_and_scope_changes_always_fetch_a_new_summary() {
        let changes: [fn(&mut Desktop); 8] = [
            invalidate,
            |s| s.costs = Default::default(),
            |s| s.filters.provider = Some("muse".into()),
            |s| s.filters.cost_type = "feature".into(),
            |s| s.filters.cost_project = "new".into(),
            |s| s.filters.cost_model = "new".into(),
            |s| s.filters.period = 2,
            |s| s.filters.cost_group = "model".into(),
        ];
        for change in changes {
            let mut s = initial();
            s.filters.page = 2;
            change(&mut s);
            let mut q = data::queries(Section::Costs, &s.filters);
            assert!(prepare(&mut s, &mut q).is_none());
            assert_eq!(q[0].name, "summary");
        }
    }

    #[test]
    fn no_accepted_summary_means_no_reuse() {
        let mut s = initial();
        s.docs.clear();
        s.filters.page = 2;
        let mut q = data::queries(Section::Costs, &s.filters);
        assert!(prepare(&mut s, &mut q).is_none());
        assert_eq!(q[0].name, "summary");
    }

    #[test]
    fn receipt_reopen_and_size_change_reuse_the_list_but_manual_refresh_does_not() {
        let mut s = initial();
        s.filters.cost_size = 25;
        let mut q = data::queries(Section::Costs, &s.filters);
        assert!(prepare(&mut s, &mut q).is_some());
        assert_eq!(input(&q, "items")["limit"], 25);
        for _ in 0..2 {
            s.filters.cost_item = Some("work-one".to_owned());
            let mut q = data::queries(Section::Costs, &s.filters);
            assert!(prepare(&mut s, &mut q).is_some());
            close_receipt(&mut s);
        }
        let mut q = data::queries(Section::Costs, &s.filters);
        assert!(prepare(&mut s, &mut q).is_none());
        assert_eq!(q[0].name, "summary");
    }

    #[test]
    fn mismatched_response_sequence_or_changed_custom_range_requires_a_new_snapshot() {
        let mut s = initial();
        s.docs.get_mut("items").unwrap()["data"]["sequence"] = json!(43);
        s.filters.page = 2;
        let mut q = data::queries(Section::Costs, &s.filters);
        assert!(prepare(&mut s, &mut q).is_none());
        s.filters.period = 3;
        s.filters.cost_start = Some("2026-12-20".into());
        s.filters.cost_end = Some("2026-12-24".into());
        let mut q = data::queries(Section::Costs, &s.filters);
        assert!(prepare(&mut s, &mut q).is_none());
        s.docs.get_mut("items").unwrap()["data"]["sequence"] = json!(42);
        s.filters.page = 3;
        s.filters.cost_end = Some("2026-12-25".into());
        let mut q = data::queries(Section::Costs, &s.filters);
        assert!(prepare(&mut s, &mut q).is_none());
        assert_eq!(q[0].name, "summary");
    }
}
