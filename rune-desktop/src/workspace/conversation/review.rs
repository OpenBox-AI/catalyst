//! Review changes: what the project's files were when the chat or one of its
//! turns began, beside what they are now. Reading only; a comment on a line
//! goes to the agent as its next message.
use super::*;
use crate::workspace::live::{
    self,
    store::{self, Row},
};
use serde_json::json;
mod evidence;
mod lines;
use lines::Side;

static REFRESH: rune::Icon =
    rune::Icon::svg("refresh-cw", include_str!("../../../assets/refresh-cw.svg"));
const PAGE: usize = 100;

#[derive(Default)]
pub(super) struct Review {
    turn: String,
    doc: Option<Value>,
    error: Option<String>,
    file: usize,
    page: usize,
    earlier: bool,
    selected: Option<(Side, usize)>,
    text: TextEdit,
    size: crate::theme::EditorSize,
    sending: Option<String>,
    folded: HashSet<String>,
    /// The turn the chat was in when this was read.
    during: Option<String>,
    /// Only the latest question's answer is shown.
    ticket: Arc<()>,
}

fn edit(s: &mut Desktop, change: impl FnOnce(&mut Review)) {
    if let Some(review) = current_mut(s).and_then(|c| c.connected.review.as_mut()) {
        change(review)
    }
}
/// Opens the review on one given comparison.
#[cfg(test)]
pub(super) fn hold(s: &mut Desktop, doc: &Value) {
    if let Some(chat) = current_mut(s) {
        chat.connected.review = Some(Review {
            doc: Some(doc.clone()),
            selected: Some((Side::After, 6)),
            ..Default::default()
        });
    }
}
#[cfg(test)]
pub(super) fn write(s: &mut Desktop, words: &str) {
    edit(s, |r| r.text = TextEdit::new(words))
}
fn close(s: &mut Desktop) {
    s.workspace.menu = None;
    if let Some(chat) = current_mut(s)
        && chat
            .connected
            .review
            .as_ref()
            .is_some_and(|r| r.sending.is_none())
    {
        chat.connected.review = None;
    }
}
pub(super) fn open(s: &mut Desktop) {
    if let Some(chat) = current_mut(s) {
        chat.connected.review = Some(Review::default());
    }
    load(s);
}

/// Compares the files again and forgets what was chosen in the old comparison.
fn load(s: &mut Desktop) {
    let Some(row) = current(s).and_then(|c| c.run.live()).map(|l| &l.row) else {
        return;
    };
    let mut request = json!({"action":"review","run":row.run,"generation":row.generation});
    let during = row.turn.clone();
    let ticket = Arc::new(());
    let mine = ticket.clone();
    edit(s, |r| {
        *r = Review {
            turn: std::mem::take(&mut r.turn),
            folded: std::mem::take(&mut r.folded),
            during,
            ticket,
            ..Default::default()
        };
        if !r.turn.is_empty() {
            request["turn"] = json!(r.turn);
        }
    });
    live::ask(s, request, None, move |s, reply| {
        if reply["kind"] == "unsupported" && reply["reason"] == "accountChanged" {
            return live::forget(s);
        }
        let chats = &mut s.workspace.conversations.chats;
        let review = chats
            .iter_mut()
            .filter_map(|c| c.connected.review.as_mut())
            .find(|r| Arc::ptr_eq(&r.ticket, &mine));
        let Some(review) = review else { return };
        if reply["kind"] == "review" {
            review.doc = Some(reply.clone());
        } else {
            review.error = Some(live::start::explain(reply));
        }
    });
}

/// A comment that was sent closes the review. A turn that began or ended
/// makes the comparison old.
pub(super) fn follow(s: &mut Desktop) {
    let Some(chat) = current_mut(s) else { return };
    let Some(row) = chat.run.live().map(|l| &l.row) else {
        return;
    };
    let Some(review) = &mut chat.connected.review else {
        return;
    };
    if let Some(before) = review.sending.clone() {
        if row.busy {
            return;
        }
        review.sending = None;
        // It arrived when it became the chat's newest message.
        let last = row.messages.last().map_or("", |m| m.turn.as_str());
        if last != before && row.error.is_none() {
            chat.connected.review = None;
        } else {
            review.error = Some("We can’t confirm your comment reached the agent. Check the chat and refresh before sending again.".into());
        }
        return;
    }
    if review.during != row.turn {
        load(s);
    }
}

fn blocked(row: &Row) -> bool {
    row.busy
        || row.turn.is_some()
        || !row.queue.is_empty()
        || row.uncertain_turn.is_some()
        || row.pending.is_some()
        || row.cancelling
        || row.disconnected
        || row.refreshing_failed
        || row.mode != store::Mode::Execute
}
fn sendable(row: &Row, r: &Review) -> bool {
    let doc = r.doc.as_ref();
    !blocked(row)
        && r.sending.is_none()
        && r.error.is_none()
        && r.selected.is_some()
        && doc.is_some_and(|d| d["version"].is_string() && d["drift"] != true)
        && !r.text.text.trim().is_empty()
        && r.text.text.len() <= 4000
}
fn send(s: &mut Desktop) {
    let Some(chat) = current(s) else { return };
    let (Some(row), Some(r)) = (chat.run.live().map(|l| &l.row), &chat.connected.review) else {
        return;
    };
    let (Some(doc), Some((side, line))) = (&r.doc, r.selected) else {
        return;
    };
    if !sendable(row, r) {
        return;
    }
    let revision = store::Revision {
        turn: (!r.turn.is_empty()).then(|| r.turn.clone()),
        version: field(doc, "version").into(),
        path: field(&doc["changes"][r.file], "path").into(),
        line,
        side: if side == Side::Before {
            store::Side::Before
        } else {
            store::Side::After
        },
        text: r.text.text.clone(),
    };
    let last = row
        .messages
        .last()
        .map(|m| m.turn.clone())
        .unwrap_or_default();
    edit(s, |r| r.sending = Some(last));
    connected::comment(s, revision);
}

fn body(value: impl Into<String>, k: &Kit, ink: rune::Color) -> El {
    text(value.into()).font(k.ty.ui).color(ink).wrap_anywhere()
}
fn small(value: impl Into<String>, ink: rune::Color) -> El {
    text(value.into())
        .font(TextStyle::new(12., 400.).lh(18.))
        .color(ink)
        .wrap_anywhere()
}

/// One list to choose from.
struct Choices {
    key: &'static str,
    title: &'static str,
    names: Vec<String>,
    selected: usize,
}

fn picker(
    s: &Desktop,
    k: &Kit,
    p: Palette,
    list: Choices,
    choose: impl Fn(&mut Desktop, usize) + Clone + 'static,
    layers: &mut Vec<El>,
) -> El {
    let Choices {
        key,
        title,
        names: options,
        selected,
    } = list;
    let sending = current(s)
        .and_then(|c| c.connected.review.as_ref())
        .is_some_and(|r| r.sending.is_some());
    let current = options.get(selected).cloned();
    Select::new(key, &options)
        .label(title)
        .appearance(SelectAppearance::Field)
        .fill()
        .disabled(sending)
        .current(current.as_deref())
        .open(s.workspace.menu == Some(key))
        .on_toggle(move |s: &mut Desktop| {
            s.workspace.menu = (s.workspace.menu != Some(key)).then_some(key)
        })
        .on_close(|s: &mut Desktop| s.workspace.menu = None)
        .on_choose(move |s: &mut Desktop, name, _| {
            s.workspace.menu = None;
            if let Some(index) = options.iter().position(|o| o == name) {
                choose(s, index)
            }
        })
        .build(&crate::theme::form_fields(k, p), layers)
        .fill(crate::theme::control_on_card(k))
        .h(36.)
}

fn comparison(change: &Value, r: &Review, p: Palette, k: &Kit) -> El {
    let status = field(change, "status");
    let side = |key: &str, empty: &str| change[key].as_str().or((status == empty).then_some(""));
    let mut name = String::new();
    if let Some(old) = change["previousPath"].as_str() {
        name = format!("{old} → ");
    }
    name += &format!("{} · {status}", field(change, "path"));
    if change["dirty"] == true {
        name += " · Already changed";
    }
    if change["untracked"] == true {
        name += " · New file";
    }
    let mut out = col().w_full().gap(8.).child(
        text(name)
            .font(k.ty.ui_medium)
            .color(p.foreground)
            .wrap_anywhere(),
    );
    out = match (side("before", "created"), side("after", "deleted")) {
        (Some(before), Some(after)) => {
            let (rows, coarse) = lines::compare(before, after);
            if rows.is_empty() {
                out.child(body("No text differences.", k, p.foreground))
            } else {
                out = out.child(small(
                    "− Before · + After · Select a changed line to comment.",
                    p.muted,
                ));
                if coarse {
                    out = out.child(small(
                        "Large change. The middle section is shown as one replacement.",
                        p.foreground,
                    ));
                }
                out.child(changed(&rows, r, p))
                    .children(pages(rows.len(), r.page, p, k))
            }
        }
        _ => out.child(body(
            "Text comparison unavailable for this file.",
            k,
            p.foreground,
        )),
    };
    if let Some(before) = change["before"].as_str() {
        let open = r.earlier;
        let mut earlier = col().w_full().items_start().gap(8.).child(
            Button::new("Earlier version")
                .icon(crate::branding::lucide_icon("file-text"))
                .variant(ButtonVariant::Outline)
                .control_size(ControlSize::Small)
                .on_press(|s: &mut Desktop| edit(s, |r| r.earlier = !r.earlier))
                .build(k)
                .expanded(open)
                .key("review-earlier")
                .press_on_return(),
        );
        if open {
            let words = if before.is_empty() {
                "Empty file"
            } else {
                before
            };
            earlier = earlier
                .child(small(
                    "Compare with your current file before copying any lines back.",
                    p.muted,
                ))
                .child(
                    col()
                        .key("review-earlier-text")
                        .w_full()
                        .max_h(192.)
                        .padding(12.)
                        .radius(6.)
                        .fill(p.sunken)
                        .focusable(true)
                        .scroll(ScrollSpec {
                            stick_bottom: false,
                        })
                        .child(
                            text(words.to_owned())
                                .font(TextStyle::new(12., 400.).mono().lh(18.))
                                .color(p.foreground)
                                .wrap_anywhere()
                                .selectable(true),
                        ),
                );
        }
        out = out.child(earlier);
    }
    out
}

fn changed(rows: &[lines::Line], r: &Review, p: Palette) -> El {
    let mut list = col()
        .key("review-lines")
        .role("region")
        .label("Changed lines")
        .focusable(true)
        .w_full()
        .max_h(240.)
        .radius(8.)
        .border(1., p.border)
        .scroll(ScrollSpec {
            stick_bottom: false,
        });
    for line in rows.iter().skip(r.page * PAGE).take(PAGE) {
        if line.gap {
            list = list.child(
                rune::row()
                    .w_full()
                    .px(12.)
                    .fill(p.sunken)
                    .child(small("…", p.muted)),
            );
        }
        let (side, number) = (line.side, line.number);
        let (mark, name) = match side {
            Side::Before => ("−", "before"),
            Side::After => ("+", "after"),
            Side::Context => (" ", ""),
        };
        let ink = if side == Side::Context {
            p.muted
        } else {
            p.foreground
        };
        let mono = |value: String, ink| {
            text(value)
                .font(TextStyle::new(12., 400.).mono().lh(18.))
                .color(ink)
        };
        let words = line.text.trim_end_matches('\n');
        let words = words.strip_suffix('\r').unwrap_or(words);
        let mut content = rune::row()
            .key(format!("review-line-{name}-{number}"))
            .w_full()
            .items_start()
            .gap(8.)
            .px(8.)
            .py(5.)
            .child(
                rune::row()
                    .w(56.)
                    .justify_end()
                    .child(mono(format!("{number} {mark}"), p.muted)),
            )
            .child(
                mono(words.to_owned(), ink)
                    .min_w(0.)
                    .grow(1.)
                    .shrink()
                    .wrap_anywhere(),
            );
        if side != Side::Context {
            let ending = if !line.text.ends_with('\n') {
                Some("No newline")
            } else {
                line.text.ends_with("\r\n").then_some("CRLF")
            };
            content = content.children(ending.map(|e| mono(e.into(), p.muted)));
            let on = r.selected == Some((side, number));
            content = content
                .role("button")
                .label(format!("Comment on {name} line {number} {}", line.text))
                .checked(on)
                .focusable(true)
                .press_on_return()
                .focus_ring(2., -2., p.ring)
                .fill(if side == Side::Before {
                    p.destructive.alpha(0.1)
                } else {
                    p.primary.alpha(0.1)
                })
                .on_press(move |s: &mut Desktop| {
                    edit(s, |r| {
                        if r.sending.is_none() && r.selected != Some((side, number)) {
                            r.text = TextEdit::new("");
                            r.selected = Some((side, number));
                        }
                    })
                });
            if on {
                content = content.border(2., p.ring);
            }
        }
        list = list.child(content);
    }
    list
}

fn pages(count: usize, page: usize, p: Palette, k: &Kit) -> Option<El> {
    let last = count.div_ceil(PAGE);
    (last > 1).then(|| {
        rune::row()
            .w_full()
            .items_center()
            .justify_between()
            .child(
                crate::theme::secondary_button(k, "Previous", |b| {
                    b.disabled(page == 0)
                        .on_press(|s: &mut Desktop| edit(s, |r| r.page -= 1))
                })
                .key("review-previous"),
            )
            .child(small(format!("Page {} of {last}", page + 1), p.foreground))
            .child(
                crate::theme::secondary_button(k, "Next", |b| {
                    b.disabled(page + 1 >= last)
                        .on_press(|s: &mut Desktop| edit(s, |r| r.page += 1))
                })
                .key("review-next"),
            )
    })
}

fn comment(row: &Row, r: &Review, agent: &str, p: Palette, k: &Kit) -> Option<El> {
    let (side, line) = r.selected?;
    let side = if side == Side::Before {
        "before"
    } else {
        "after"
    };
    let area = rune_kit::TextArea::new(&r.text)
        .label("Comment")
        .width(None)
        .wrap_anywhere()
        .read_only(r.sending.is_some())
        .on_edit(|s: &mut Desktop| {
            let chat = current_mut(s).expect("mounted review");
            &mut chat.connected.review.as_mut().expect("mounted review").text
        });
    let field = r.size.field(area, "review-comment", k.ty.ui, p, k, |s| {
        let review = current_mut(s)?.connected.review.as_mut()?;
        Some(&mut review.size)
    });
    let mut out = col()
        .w_full()
        .gap(8.)
        .child(el().w_full().h(1.).fill(p.border))
        .child(body(
            format!("Comment on {side} line {line}"),
            k,
            p.foreground,
        ))
        .child(field)
        .child(small(
            format!(
                "Send your comment to {agent} with the line it’s about. The agent may change files."
            ),
            p.muted,
        ));
    if r.text.text.len() > 4000 {
        out = out
            .child(body("Keep the comment under 4,000 characters.", k, p.foreground).role("alert"));
    }
    if blocked(row) {
        out = out.child(
            body(
                "You can send this when the chat is connected, in Make changes mode, and not busy.",
                k,
                p.foreground,
            )
            .role("status"),
        );
    }
    Some(
        out.child(
            rune::row().child(
                Button::new("Send to agent")
                    .variant(ButtonVariant::Contrast)
                    .disabled(!sendable(row, r))
                    .on_press(send)
                    .build(k)
                    .key("review-send")
                    .press_on_return(),
            ),
        ),
    )
}

pub(super) fn dialog(
    s: &Desktop,
    chat: &Chat,
    p: Palette,
    k: &Kit,
    layers: &mut Vec<El>,
) -> Option<El> {
    let row = &chat.run.live()?.row;
    let r = chat.connected.review.as_ref()?;
    let device = if s.windows { "PC" } else { "Mac" };
    // The current turn has nothing to compare yet.
    let first = row.messages.len().saturating_sub(4);
    let mut scopes = vec![(String::new(), "Entire conversation".to_owned())];
    for (i, message) in row.messages.iter().enumerate().skip(first) {
        if row.turn.as_ref() != Some(&message.turn) {
            let words: String = message.text.chars().take(64).collect();
            let words = if words.is_empty() {
                "Attachment".into()
            } else {
                words
            };
            scopes.push((message.turn.clone(), format!("Turn {} · {words}", i + 1)));
        }
    }
    let chosen = scopes.iter().position(|(id, _)| *id == r.turn);
    let names = scopes.iter().map(|(_, name)| name.clone()).collect();
    let mut menus = Vec::new();
    let scope = picker(
        s,
        k,
        p,
        Choices {
            key: "review-scope",
            title: "Review scope",
            names,
            selected: chosen.unwrap_or(0),
        },
        move |s, i| {
            let turn = scopes[i].0.clone();
            edit(s, |r| r.turn = turn);
            load(s);
        },
        &mut menus,
    );
    let mut content = col()
        .key("review-body")
        .w_full()
        .px(25.)
        .gap(16.)
        .min_h(0.)
        .shrink()
        .scroll(ScrollSpec {
            stick_bottom: false,
        })
        .child(body(
            format!("This compares files on this {device} only. Catalyst can’t tell who made each change or undo it safely."),
            k,
            p.muted,
        ))
        .child(
            rune::row()
                .w_full()
                .items_center()
                .gap(8.)
                .child(scope.grow(1.).min_w(0.).shrink())
                .child(
                    crate::theme::secondary_button(k, "Refresh", |b| {
                        b.disabled(r.sending.is_some())
                            .icon(&REFRESH)
                            .on_press(load)
                    })
                    .key("review-refresh")
                    .press_on_return(),
                ),
        )
        .child(evidence::view(row, r, chat.name(), p, k));
    if let Some(error) = &r.error {
        content = content.child(body(error.clone(), k, p.foreground).role("alert"));
    }
    match &r.doc {
        None if r.error.is_none() => {
            content = content.child(body("Comparing files…", k, p.foreground).role("status"))
        }
        None => (),
        Some(doc) => {
            let changes = array(&doc["changes"]);
            let n = changes.len();
            content = content.child(body(
                format!(
                    "{n} {} · {}",
                    if n == 1 { "file" } else { "files" },
                    field(doc, "git")
                ),
                k,
                p.foreground,
            ));
            if doc["incomplete"] == true {
                content = content.child(
                    body("Some files may be missing, such as hidden, private, generated or very large files.", k, p.foreground)
                        .role("status"),
                );
            }
            if doc["drift"] == true {
                content = content.child(
                    body("The project changed since this comparison. Refresh and check the current files.", k, p.foreground)
                        .role("alert"),
                );
            }
            if let Some(change) = changes.get(r.file) {
                let files = changes
                    .iter()
                    .map(|c| format!("{} · {}", field(c, "status"), field(c, "path")))
                    .collect();
                let file = picker(
                    s,
                    k,
                    p,
                    Choices {
                        key: "review-file",
                        title: "Changed file",
                        names: files,
                        selected: r.file,
                    },
                    |s, i| {
                        edit(s, |r| {
                            r.file = i;
                            r.page = 0;
                            r.earlier = false;
                            r.selected = None;
                            r.text = TextEdit::new("");
                        })
                    },
                    &mut menus,
                );
                content = content
                    .child(file)
                    .child(comparison(change, r, p, k))
                    .children(comment(row, r, chat.name(), p, k));
            } else {
                content = content.child(body(
                    "No changes found in the files compared.",
                    k,
                    p.foreground,
                ));
            }
        }
    }
    let foot = rune::row().w_full().justify_end().padding(25.).child(
        crate::theme::dialog_button(k, "Close", |b| {
            b.disabled(r.sending.is_some()).on_press(close)
        })
        .key("review-close")
        .press_on_return(),
    );
    let dialog = crate::shell::modal("review", "Review changes", 768., close, content, foot, p);
    layers.push(dialog);
    layers.extend(menus);
    None
}
