use super::*;

fn visible(s: &Desktop, run: &Talk) -> bool {
    let filters = &s.filters;
    let live = run.live().map(|l| &l.row);
    // Once its record is listed, that row stands for the chat.
    let listed = live.is_some_and(|run| {
        !run.disconnected && rows_for_toolbar(s).any(|r| connected::matches(run, r))
    });
    if listed {
        return false;
    }
    // Without a filter an unlisted conversation always stays reachable. Filters
    // and the search look at saved history.
    if filters.provider.is_none() && filters.state.is_none() && filters.search.trim().is_empty() {
        return true;
    }
    filters
        .provider
        .as_ref()
        .is_none_or(|id| *id == run.provider())
        && filters
            .state
            .as_deref()
            .is_none_or(|state| state == "needs-you" && run.permission())
        && filters.search.trim().is_empty()
        && live.is_none_or(|run| !run.disconnected)
        && (!run.messages().is_empty() || run.permission())
}

#[derive(Default)]
pub(in crate::workspace) struct LiveRows<'a> {
    grouped: HashMap<&'a str, Vec<usize>>,
    standalone: Vec<(&'a str, Vec<usize>)>,
}

impl<'a> LiveRows<'a> {
    pub(in crate::workspace) fn new(s: &'a Desktop, groups: &'a [Project]) -> Self {
        let mut rows = Self::default();
        for (i, chat) in s.workspace.conversations.chats.iter().enumerate().rev() {
            if !visible(s, &chat.run) {
                continue;
            }
            let path = chat.run.path();
            if let Some(group) = groups.iter().find(|g| {
                g.items
                    .iter()
                    .any(|item| field(item.row, "project_root") == path)
            }) {
                rows.grouped.entry(&group.key).or_default().push(i);
            } else if let Some((_, indices)) = rows
                .standalone
                .iter_mut()
                .find(|(folder, _)| *folder == path)
            {
                indices.push(i);
            } else {
                rows.standalone.push((path, vec![i]));
            }
        }
        rows
    }

    pub(in crate::workspace) fn is_empty(&self) -> bool {
        self.grouped.is_empty() && self.standalone.is_empty()
    }

    pub(in crate::workspace) fn standalone(&self, s: &Desktop, p: Palette, mut list: El) -> El {
        for (folder, indices) in &self.standalone {
            let items = col().min_w(0.).grow(1.).shrink().gap(1.);
            list = list.child(
                col()
                    .w_full()
                    .gap(1.)
                    .child(row().px(8.).h(32.).items_center().child(
                        label(new_chat::last(folder), 14., 600., p.secondary_text).truncate(),
                    ))
                    .child(
                        row()
                            .w_full()
                            .child(el().w(12.))
                            .child(el().w(1.).fill(p.border))
                            .child(render(s, p, indices, items)),
                    ),
            );
        }
        list
    }

    pub(in crate::workspace) fn list(
        &self,
        s: &Desktop,
        p: Palette,
        group: &Project,
        list: El,
    ) -> El {
        match self.grouped.get(group.key.as_str()) {
            Some(indices) => render(s, p, indices, list),
            None => list,
        }
    }
}

fn render(s: &Desktop, p: Palette, indices: &[usize], mut list: El) -> El {
    for &i in indices {
        let chat = &s.workspace.conversations.chats[i];
        let selected = s.workspace.conversations.active == Some(i);
        let mut caption = row().w_full().child(label(chat.name(), 12., 400., p.muted));
        let waiting = chat.run.permission()
            || selected && (chat.run.question().is_some() || chat.connected.waiting());
        let gone = chat.run.live().is_some_and(|l| l.row.disconnected);
        let state = if waiting {
            Some("Waiting for you")
        } else if chat.run.busy() {
            Some(chat.status())
        } else {
            gone.then_some("Disconnected")
        };
        if let Some(state) = state {
            caption = caption.child(label(" · ", 12., 400., p.muted)).child(label(
                state,
                12.,
                if waiting { 600. } else { 400. },
                if waiting { p.primary } else { p.muted },
            ));
        }
        let button = bar(
            format!("turn-chat-{i}"),
            format!("{} {} {}", chat.title(), chat.name(), chat.status()),
            p,
            move |s| select(s, i),
        )
        .h(50.)
        .px(8.)
        .grow(1.)
        .shrink()
        .min_w(0.)
        .child(
            col()
                .gap(1.)
                .w_full()
                .child(
                    label(
                        chat.title(),
                        14.,
                        if selected { 600. } else { 400. },
                        p.secondary_text,
                    )
                    .truncate(),
                )
                .child(caption),
        );
        list = list.child(row().w_full().pl(6.).child(if selected {
            button.fill(p.sunken).current(rune::Current::Page)
        } else {
            button
        }));
    }
    list
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    #[ignore = "requires exported offline workspace turns"]
    fn unlisted_chat_survives_legacy_search_and_follows_activity_filters() {
        let root = std::path::PathBuf::from(std::env::var_os("RUNE_SETUP_FIXTURES").unwrap());
        let mut s = crate::fixtures::open(&root).unwrap();
        s.go(crate::Section::Workspace);
        let mut rt = rune::Runtime::new(s, crate::view, (1100., 740.), rune::Env::new(false, 1.));
        rt.frame(0.);
        rt.update(|s, tx| {
            new_chat(s, tx);
            s.workspace.draft.text = TextEdit::new("Fix the README");
            send(s, tx);
        });
        let s = &mut rt.state;
        let provider = current(s).unwrap().run.provider().to_owned();
        let projects = visible_projects(s);
        let live = LiveRows::new(s, &projects.groups);
        assert!(live.standalone.is_empty());
        assert!(!live.is_empty());
        s.filters.search = "no such saved chat".into();
        s.filters.provider = Some("muse".into());
        // While a replacement page loads, no saved project can host the chat.
        s.loading = true;
        s.docs.remove("sessions");
        let projects = visible_projects(s);
        assert!(projects.groups.is_empty());
        let live = LiveRows::new(s, &projects.groups);
        assert_eq!(live.standalone.len(), 1);
        rt.frame(0.);
        assert!(rt.find("turn-chat-0").is_some());
        let s = &mut rt.state;
        s.filters.provider = None;
        assert!(LiveRows::new(s, &[]).is_empty());
        s.filters.search.clear();
        assert!(!LiveRows::new(s, &[]).is_empty());
        s.filters.provider = Some("muse".into());
        assert!(LiveRows::new(s, &[]).is_empty());
        s.filters.provider = Some(provider);
        s.filters.state = Some("needs-you".into());
        assert!(LiveRows::new(s, &[]).is_empty());
        let run = current_mut(s).unwrap().run.tape().unwrap();
        while run.busy() && !run.permission() {
            run.step();
        }
        assert!(run.permission());
        assert!(!LiveRows::new(s, &[]).is_empty());
        s.filters.all_activity = true;
        assert!(!LiveRows::new(s, &[]).is_empty());
        s.filters.state = Some("released".into());
        assert!(LiveRows::new(s, &[]).is_empty());
    }
}
