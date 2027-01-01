//! Project pending browser questions into the local Decisions view. Display
//! identifiers are never sent to the CLI or used to authorize a response.
use super::*;
use serde_json::json;
use std::sync::Arc;

fn available(s: &Desktop) -> bool {
    s.preview.is_some()
        && s.reader.is_none()
        && !s.in_setup
        && !s.closed
        && s.nav.current() == crate::Section::Decisions
}

fn group(chat: &Chat) -> Option<Value> {
    let mut question = chat.run.question()?.clone();
    let (goal, _) = chat.run.linked_goal()?;
    let id = format!("preview-question-{}", chat.question_serial);
    question["id"] = id.clone().into();
    question["session_ref"] = id.clone().into();
    question["action"] =
        json!({"type":"answer","question_id":question["question_id"],"session_ref":id});
    Some(
        json!({"session_ref":id,"provider":chat.run.provider(),"project_root":chat.run.path(),
        "project":chat.folder(),"goal":goal["text"],"kind":"rule","last_activity":question["asked_at"],
        "item_count":1,"remaining_items":0,"items":[question]}),
    )
}

#[derive(Clone)]
pub(crate) enum Binding {
    Turn(Arc<()>),
    Saved(Arc<Value>),
}

// Match the complete original decision, its session detail and both recorded
// outcomes. No local action can be built from an arbitrary session identifier.
fn selected_question(s: &Desktop, item: &Value) -> bool {
    s.preview.is_some()
        && s.reader.is_none()
        && !s.closed
        && !s.in_setup
        && s.workspace.goal
        && super::super::full_session(s)
        && super::super::actions::menu(s).is_some()
        && super::super::actions::detail(s).is_some_and(|doc| {
            doc["session_ref"] == item["session_ref"]
                && doc["tool"] == item["provider"]
                && array(&doc["questions"]).contains(item)
        })
}
fn recorded_outcomes<'a>(s: &'a Desktop, item: &Value) -> Option<&'a Value> {
    if ((!available(s) || s.filters.resolved) && !selected_question(s, item))
        || item["action"]["type"] != "answer"
    {
        return None;
    }
    let id = item["id"].as_str()?;
    let session = item["session_ref"].as_str()?;
    if id.is_empty()
        || s.workspace.conversations.answered.contains_key(id)
        || item["action"]["session_ref"] != session
        || item["action"]["question_id"] != item["question_id"]
    {
        return None;
    }
    let detail = s.recorded(&["session", "show", "--session-ref", session])?;
    if detail["session_ref"] != session
        || detail["tool"] != item["provider"]
        || detail["archived"] == true
        || !detail["backup_id"].is_null()
        || !detail["questions"].as_array()?.contains(item)
    {
        return None;
    }
    let mut matches = s
        .preview
        .as_ref()?
        .saved_answers
        .as_array()?
        .iter()
        .filter(|r| r["id"] == id);
    let row = matches.next()?;
    if matches.next().is_some()
        || row["session_ref"] != session
        || row["question_id"] != item["question_id"]
    {
        return None;
    }
    for (key, outcome) in [("allow", "once"), ("deny", "decline")] {
        let result = &row[key];
        if result["outcome"] != outcome
            || result["actor"] != "human"
            || result["action"]["type"] != "open_session"
            || result["action"]["session_ref"] != session
            || !result["resolved_at"].is_string()
            || item
                .as_object()?
                .iter()
                .any(|(k, v)| k != "action" && result[k] != *v)
        {
            return None;
        }
    }
    Some(row)
}
fn saved_projection(s: &Desktop, docs: &mut crate::data::Documents) {
    let answers = &s.workspace.conversations.answered;
    if answers.is_empty() {
        return;
    }
    if let Some(items) = docs
        .get_mut("session_detail")
        .and_then(|d| d["questions"].as_array_mut())
    {
        items.retain(|item| !answers.contains_key(field(item, "id")));
    }
    if !available(s) {
        return;
    }
    let Some(origin) = s.recorded(&["attention"]) else {
        return;
    };
    for (name, resolved) in [
        ("attention", s.filters.resolved),
        ("attention_other", !s.filters.resolved),
    ] {
        let Some(doc) = docs.get_mut(name) else {
            continue;
        };
        let mut groups = Vec::new();
        let mut counts = json!({});
        let mut total = 0u64;
        for base in array(&origin["groups"]) {
            let mut group = base.clone();
            let mut items = Vec::new();
            for item in array(&base["items"]) {
                match (answers.get(field(item, "id")), resolved) {
                    (Some(result), true) => items.push(result.clone()),
                    (None, false) => items.push(item.clone()),
                    _ => {}
                }
            }
            let remaining = if resolved {
                0
            } else {
                base["remaining_items"].as_u64().unwrap_or_default()
            };
            let count = remaining + items.len() as u64;
            if count == 0 {
                continue;
            }
            total += count;
            let provider = field(base, "provider");
            counts[provider] = (counts[provider].as_u64().unwrap_or_default() + count).into();
            group["items"] = Value::Array(items);
            group["item_count"] = count.into();
            group["remaining_items"] = remaining.into();
            groups.push(group);
        }
        doc["total_items"] = total.into();
        doc["provider_counts"] = counts;
        doc["total_groups"] = groups.len().into();
        doc["page"]["total"] = groups.len().into();
        doc["page"]["pages"] = groups.len().div_ceil(5).into();
        doc["groups"] = Value::Array(groups);
    }
}

pub(crate) fn project(s: &Desktop, docs: &mut crate::data::Documents) {
    saved_projection(s, docs);
    if !available(s) {
        return;
    }
    let name = if s.filters.resolved {
        "attention_other"
    } else {
        "attention"
    };
    let Some(doc) = docs.get_mut(name) else {
        return;
    };
    let mut pending: Vec<_> = s
        .workspace
        .conversations
        .chats
        .iter()
        .filter(|chat| {
            chat.run.question().is_some()
                && s.filters
                    .provider
                    .as_ref()
                    .is_none_or(|id| id == chat.run.provider())
        })
        .collect();
    if pending.is_empty()
        && !s
            .preview
            .as_ref()
            .is_some_and(|v| v.saved_answers.is_array())
    {
        return;
    }
    pending.sort_by_key(|c| std::cmp::Reverse(c.question_serial));
    let mut groups = Vec::new();
    for chat in pending {
        if let Some(item) = group(chat) {
            let count = &mut doc["provider_counts"][&chat.run.provider()];
            *count = count.as_u64().unwrap_or_default().saturating_add(1).into();
            groups.push(item);
        }
    }
    let count = groups.len() as u64;
    for key in ["total_items", "total_groups"] {
        doc[key] = doc[key]
            .as_u64()
            .unwrap_or_default()
            .saturating_add(count)
            .into();
    }
    let total = doc["total_groups"].as_u64().unwrap_or_default();
    doc["page"]["total"] = total.into();
    doc["page"]["pages"] = total.div_ceil(5).into();
    let page = if s.filters.resolved {
        1
    } else {
        s.filters.page.max(1).min(total.div_ceil(5).max(1))
    };
    doc["page"]["number"] = page.into();
    if let Some(items) = doc["groups"].as_array_mut() {
        groups.append(items);
        *items = groups
            .into_iter()
            .skip((page as usize - 1) * 5)
            .take(5)
            .collect();
    }
}

pub(crate) fn key(s: &Desktop, display: &Value, item: &Value) -> Option<Binding> {
    if !available(s) || s.filters.resolved {
        if !selected_question(s, item) {
            return None;
        }
        recorded_outcomes(s, item)?;
        return Some(Binding::Saved(Arc::new(item.clone())));
    }
    if display["session_ref"] == item["session_ref"] && recorded_outcomes(s, item).is_some() {
        return Some(Binding::Saved(Arc::new(item.clone())));
    }
    s.workspace.conversations.chats.iter().find_map(|chat| {
        let key = chat.run.decision_key()?;
        (group(chat)?.eq(display)).then_some(Binding::Turn(key))
    })
}
fn index(s: &Desktop, key: &Arc<()>) -> Option<usize> {
    if !available(s) || s.filters.resolved {
        return None;
    }
    s.workspace.conversations.chats.iter().position(|chat| {
        chat.run
            .decision_key()
            .is_some_and(|current| Arc::ptr_eq(&current, key))
            && s.filters
                .provider
                .as_ref()
                .is_none_or(|id| id == chat.run.provider())
    })
}

pub(crate) fn open(s: &mut Desktop, binding: &Binding) {
    match binding {
        Binding::Turn(key) => {
            if let Some(i) = index(s, key) {
                s.workspace.conversations.return_to = Some(i);
                s.go(crate::Section::Workspace);
            }
        }
        Binding::Saved(item) => {
            if recorded_outcomes(s, item).is_some() {
                open_saved(s, field(item, "session_ref"));
            }
        }
    }
}
pub(crate) fn open_saved(s: &mut Desktop, id: &str) {
    s.workspace.conversations.return_to = None;
    crate::pages::open_session(s, id.to_owned());
    if s.nav.current() == crate::Section::Workspace {
        s.workspace.tour_tab(true);
    }
}

pub(crate) fn answer(
    s: &mut Desktop,
    tx: &mut Tx,
    binding: &Binding,
    allow: bool,
) -> Option<String> {
    let agent = match binding {
        Binding::Turn(key) => {
            let i = index(s, key)?;
            let chat = &mut s.workspace.conversations.chats[i];
            if !chat.run.tape().is_some_and(|t| t.answer_rule(key, allow)) {
                return None;
            }
            chat.rule_prompt = Default::default();
            chat.name().to_owned()
        }
        Binding::Saved(item) => {
            if !selected_question(s, item)
                && !array(&s.docs.get("attention")?["groups"])
                    .iter()
                    .any(|g| array(&g["items"]).contains(item))
            {
                return None;
            }
            let result = recorded_outcomes(s, item)?[if allow { "allow" } else { "deny" }].clone();
            s.workspace
                .conversations
                .answered
                .insert(field(item, "id").to_owned(), result);
            crate::pages::provider(field(item, "provider")).to_owned()
        }
    };
    // The browser refreshes Waiting after an answer. Answered retains its
    // last observed count until that tab is opened.
    let inactive = s.docs.remove("attention_other");
    s.refresh();
    if let Some(snapshot) = inactive {
        s.docs.insert("attention_other", snapshot);
    }
    tx.wake_after(std::time::Duration::ZERO);
    Some(if allow {
        format!(
            "Allowed once. No rule changed. Go back to {agent} and tell it to continue. If it tries this again later, Catalyst will ask you again."
        )
    } else {
        format!("Kept blocked. {agent} was told not to do this.")
    })
}
