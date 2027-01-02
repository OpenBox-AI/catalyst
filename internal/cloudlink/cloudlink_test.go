package cloudlink

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const (
	thread = "46581a6f-fe7b-50e1-ac7a-f876585f6b1f"
	repo   = "github.com/acme/shop"
)

type link struct {
	store  Store
	client *Client
	url    string
	key    string
	trace  string
	now    *time.Time
}

func newLink(t *testing.T) link {
	t.Helper()
	home := t.TempDir()
	t.Setenv("OPENBOX_HOME", home)
	t.Setenv("HOME", home)
	now := time.Now().UTC()
	l := link{trace: filepath.Join(home, "trace"), now: &now}
	l.store = Store{Home: home, Now: func() time.Time { return *l.now }}
	key, err := l.store.NewKey(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer((&Server{Store: l.store, TraceDir: l.trace, Poll: 5 * time.Millisecond}).Handler())
	t.Cleanup(srv.Close)
	l.url, l.key = srv.URL, key
	if l.client, err = NewClient(srv.URL, key); err != nil {
		t.Fatal(err)
	}
	return l
}

func question(id string) AskRequest {
	return AskRequest{Session: thread, Repo: repo, Question: id, Tool: "Bash", Summary: "Catalyst paused a command", Action: "make deploy"}
}

func TestOnlyTheKeyOpensTheLink(t *testing.T) {
	l := newLink(t)
	for _, key := range []string{"", "obcl_wrong", l.key + "x"} {
		c, err := NewClient(l.url, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Rules(t.Context()); !errors.Is(err, ErrRefused) {
			t.Errorf("key %q: err = %v", key, err)
		}
	}
	if _, err := l.client.Rules(t.Context()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(l.store.path())
	if err != nil || strings.Contains(string(raw), l.key) {
		t.Errorf("the key itself is stored (err %v)", err)
	}
	if err := l.store.Disconnect(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := l.client.Rules(t.Context()); !errors.Is(err, ErrRefused) {
		t.Errorf("after disconnect: err = %v", err)
	}
}

// The key can ask and never answer: no field of a question is read as one,
// and no other request exists.
func TestTheKeyCannotApprove(t *testing.T) {
	l := newLink(t)
	post := func(path, body string) (int, string) {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, l.url+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+l.key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out AskReply
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out.Status
	}
	code, status := post("/v1/asks", `{"session":"s1","question":"q1","summary":"x","action":"y","answer":"once","status":"once","answered_at":"2026-01-01T00:00:00Z"}`)
	if code != http.StatusOK || status != StatusWaiting {
		t.Errorf("a question with an answer in it: %d %q", code, status)
	}
	for _, path := range []string{"/v1/asks/Q-1", "/v1/answers", "/v1/asks/Q-1/answer", "/v2/rules"} {
		if code, _ := post(path, `{"answer":"once"}`); code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s = %d", path, code)
		}
	}
}

func TestAnAnswerReachesTheWaitingThread(t *testing.T) {
	for _, tc := range []struct {
		once bool
		want string
	}{{true, StatusOnce}, {false, StatusNo}} {
		l := newLink(t)
		got := make(chan AskReply, 1)
		go func() {
			r, _ := l.client.Ask(context.Background(), question("q1"), 10*time.Second)
			got <- r
		}()
		session := LocalSession(thread)
		for range 400 {
			if asks, _ := l.store.SessionAsks(session); len(asks) == 1 {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if _, err := l.store.Answer(t.Context(), session, "q-1", tc.once); err != nil {
			t.Fatal(err)
		}
		if r := <-got; r.Status != tc.want || r.ID != "Q-1" {
			t.Errorf("reply = %+v, want %s", r, tc.want)
		}
		if q, err := l.store.Answer(t.Context(), session, "Q-1", !tc.once); !errors.Is(err, ErrNoAsk) || q.Answer != tc.want {
			t.Errorf("a second answer: %+v, %v", q, err)
		}
	}
}

func TestAQuestionIsAskedOnceAndLapses(t *testing.T) {
	l := newLink(t)
	ask := func(id string) AskReply {
		r, err := l.client.Ask(t.Context(), question(id), 0)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if a, b := ask("q1"), ask("q1"); a != b || a.ID != "Q-1" || a.Status != StatusWaiting {
		t.Errorf("asked twice: %+v %+v", a, b)
	}
	if r := ask("q2"); r.ID != "Q-2" {
		t.Errorf("second question: %+v", r)
	}
	session := LocalSession(thread)
	*l.now = l.now.Add(AskLife)
	if _, err := l.store.Answer(t.Context(), session, "Q-1", true); !errors.Is(err, ErrNoAsk) {
		t.Errorf("a lapsed question took an answer: %v", err)
	}
	if r := ask("q1"); r.ID != "Q-3" || r.Status != StatusWaiting {
		t.Errorf("a lapsed question asked again: %+v", r)
	}
	if _, err := l.store.Answer(t.Context(), session, "Q-3", true); err != nil {
		t.Fatal(err)
	}
	*l.now = l.now.Add(AskLife - time.Second)
	if r := ask("q1"); r.Status != StatusOnce {
		t.Errorf("a late retry within the hour: %+v", r)
	}
	*l.now = l.now.Add(time.Second)
	if r := ask("q1"); r.Status != StatusWaiting || r.ID == "Q-3" {
		t.Errorf("an allow once outlived its hour: %+v", r)
	}
}

func TestOpenQuestionsAreBounded(t *testing.T) {
	l := newLink(t)
	for i := range maxOpenAsks {
		if _, err := l.store.ask(t.Context(), question("q"+string(rune('A'+i%26))+string(rune('a'+i/26)))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.store.ask(t.Context(), question("one-more")); !errors.Is(err, ErrTooMany) {
		t.Errorf("err = %v", err)
	}
}

// What is shown beside an approval cannot hide or reorder itself.
func TestQuestionTextIsPlain(t *testing.T) {
	l := newLink(t)
	r := question("q1")
	r.Summary = "rm \u202egnp.txt\n\x1b[2K\u200bdone " + strings.Repeat("a", 2000)
	a, err := l.store.ask(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	r = question("q2")
	r.Action = "echo a\n\u202eb\x1b[2K " + strings.Repeat("a", maxAction)
	if b, err := l.store.ask(t.Context(), r); err != nil || !strings.HasPrefix(b.Action, "echo a\nb[2K a") || !strings.HasSuffix(b.Action, "[cut]") {
		t.Errorf("action = %.40q, %v", b.Action, err)
	}
	r.Question, r.Action = "q3", " \n"
	if _, err := l.store.ask(t.Context(), r); !errors.Is(err, errInvalid) {
		t.Errorf("a question that shows no action: %v", err)
	}
	if strings.ContainsAny(a.Summary, "\u202e\n\x1b\u200b") || len([]rune(a.Summary)) != maxSummary {
		t.Errorf("summary = %q", a.Summary)
	}
}

func TestRulesArePersonalPlusTheConnectedRepository(t *testing.T) {
	l := newLink(t)
	write := func(p, v string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	checkout := t.TempDir()
	write(filepath.Join(l.store.Home, "rules.yaml"), "personal")
	write(filepath.Join(l.store.Home, "rules.lock.yaml"), "personal lock")
	write(filepath.Join(checkout, ".openbox", "constraints.yaml"), "shop")
	if err := l.store.ConnectRepo(t.Context(), repo, checkout); err != nil {
		t.Fatal(err)
	}
	broken := t.TempDir()
	if err := os.MkdirAll(filepath.Join(broken, ".openbox", "constraints.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}
	const other = "github.com/acme/broken"
	if err := l.store.ConnectRepo(t.Context(), other, broken); err != nil {
		t.Fatal(err)
	}
	got, err := l.client.Rules(t.Context(), repo, other, "github.com/acme/unknown", "../x y")
	if err != nil || got.User != "personal" || got.UserLock != "personal lock" || len(got.Connected) != 2 || !got.Has(repo) || !got.Has(other) || got.Has("github.com/acme/unknown") || got.Has("") ||
		len(got.Repos) != 1 || got.Repos[repo].Rules != "shop" {
		t.Errorf("rules = %+v, %v", got, err)
	}
	none, err := l.client.Rules(t.Context())
	if err != nil || none.User != "personal" || len(none.Repos) != 0 || len(none.Connected) != 2 || none.Version == got.Version {
		t.Errorf("no repository asked for: %+v, %v", none, err)
	}
}

func traceLine(t *testing.T, session, summary string) string {
	t.Helper()
	raw, err := json.Marshal(trace.Record{TS: time.Now().Add(-time.Hour).UTC(), Provider: Provider, SessionID: session, SessionRef: "sref1_" + strings.Repeat("a", 64),
		Stage: "hook.out", Summary: summary, Correlation: &trace.Correlation{ThreadID: session, SessionContextRef: "sref1_x"}})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw) + "\n"
}

func TestHistoryArrivesOnceInItsOwnSession(t *testing.T) {
	l := newLink(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "trace-2026-12-30.jsonl")
	add := func(s string) {
		t.Helper()
		f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	add(traceLine(t, thread, "one") + "not json\n" + `{"stage":"proc.exit"}` + "\n")
	add(`{"session_id":"` + thread + `","stage":"check.label"}` + "\n")
	add(strings.Repeat("x", historyBatch+100) + "\n" + traceLine(t, thread, "two"))
	add(`{"session_id":"half`) // still being written
	cursors := map[string]int64{}
	send := func() {
		t.Helper()
		if err := l.client.SendHistory(t.Context(), dir, "m1", repo, cursors, false); err != nil {
			t.Fatal(err)
		}
	}
	send()
	send()
	clear(cursors) // a machine that forgot where it was
	send()
	recs, _, err := trace.Read(l.trace, func(r trace.Record) bool { return r.Proc == "cloud" })
	if err != nil || len(recs) != 2 || recs[0].Summary != "one" || recs[1].Summary != "two" {
		t.Fatalf("records = %+v, %v", recs, err)
	}
	local := LocalSession(thread)
	for _, r := range recs {
		if r.SessionID != local || r.Correlation.ThreadID != local || r.SessionRef == "sref1_"+strings.Repeat("a", 64) ||
			r.Correlation.SessionContextRef != r.SessionRef || time.Since(r.TS) < 50*time.Minute {
			t.Errorf("record = %+v", r)
		}
	}
	// A computer that lost its place gets everything again.
	if err := os.Remove(l.store.path()); err != nil {
		t.Fatal(err)
	}
	if l.key, err = l.store.NewKey(t.Context()); err != nil {
		t.Fatal(err)
	}
	l.client, _ = NewClient(l.url, l.key)
	add("\"}\n" + traceLine(t, thread, "three"))
	send()
	if recs, _, _ = trace.Read(l.trace, func(r trace.Record) bool { return r.Proc == "cloud" }); len(recs) != 5 {
		t.Errorf("after a reset: %d records", len(recs))
	}
}

func TestTheClientOnlyTrustsAnEncryptedAddress(t *testing.T) {
	for _, bad := range []string{"", "ftp://x", "http://example.com", "http://localhost:1", "https://u:p@example.com", "https://example.com?a=b"} {
		if _, err := NewClient(bad, "k"); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	srv := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusFound))
	defer srv.Close()
	c, err := NewClient(srv.URL, "k")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Rules(t.Context()); err == nil || reached {
		t.Errorf("followed a redirect (err %v)", err)
	}
}

func TestTheServerListensOnThisComputerOnly(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", ":0", "192.168.1.2:0", "localhost:0"} {
		if err := (&Server{}).Serve(t.Context(), addr, nil); err == nil {
			t.Errorf("listened on %s", addr)
		}
	}
}

func TestHistoryKeepsNoTextWhileCaptureIsOff(t *testing.T) {
	l := newLink(t)
	raw, err := json.Marshal(trace.Record{TS: time.Now().UTC(), Provider: Provider, SessionID: thread, Stage: "activity.local", Summary: "words",
		Err: "words", Detail: map[string]any{"content": map[string]any{"input": map[string]any{"value": "words"}}}})
	if err != nil {
		t.Fatal(err)
	}
	data := string(raw) + "\n"
	if _, err := l.store.history(t.Context(), l.trace, false, HistoryRequest{Machine: "m1", File: "trace-2026-12-30.jsonl", Data: data}); err != nil {
		t.Fatal(err)
	}
	recs, _, err := trace.Read(l.trace, func(r trace.Record) bool { return r.Proc == "cloud" })
	if err != nil || len(recs) != 1 || recs[0].Summary+recs[0].Err != "" || recs[0].Detail != nil {
		t.Errorf("records = %+v, %v", recs, err)
	}
}

// With capture off, the text never leaves the cloud machine.
func TestHistorySendsNoTextWhileCaptureIsOff(t *testing.T) {
	sent := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req HistoryRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		sent += req.Data
		reply(w, HistoryReply{Next: req.Offset + int64(len(req.Data))})
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL, "k")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	data := traceLine(t, thread, "secret words") + traceLine(t, thread, "more words")
	if err := os.WriteFile(filepath.Join(dir, "trace-2026-12-30.jsonl"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.SendHistory(t.Context(), dir, "m1", repo, map[string]int64{}, true); err != nil {
		t.Fatal(err)
	}
	if len(sent) != len(data) || strings.Contains(sent, "words") || strings.Count(sent, thread) == 0 {
		t.Errorf("sent %q", sent)
	}
}

// The longest output a local session keeps arrives whole. A record that is
// longer still arrives without its text.
func TestHistoryKeepsTheResultOfALongOutput(t *testing.T) {
	l := newLink(t)
	dir := t.TempDir()
	var data []byte
	for _, output := range []string{strings.Repeat("line of output\n", trace.MaxBodyBytes/15), strings.Repeat(`"`, historyBatch)} {
		raw, err := json.Marshal(trace.Record{TS: time.Now().UTC(), Provider: Provider, SessionID: thread, Stage: "activity.local",
			Outcome: "ok", Detail: map[string]any{"output": output}})
		if err != nil {
			t.Fatal(err)
		}
		data = append(append(data, raw...), '\n')
	}
	data = append(data, traceLine(t, thread, "after")...)
	if err := os.WriteFile(filepath.Join(dir, "trace-2026-12-30.jsonl"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.client.SendHistory(t.Context(), dir, "m1", repo, map[string]int64{}, false); err != nil {
		t.Fatal(err)
	}
	recs, _, err := trace.Read(l.trace, func(r trace.Record) bool { return r.Proc == "cloud" })
	if err != nil || len(recs) != 3 || recs[0].Summary != "after" || recs[1].Detail == nil || recs[2].Outcome != "ok" || recs[2].Detail != nil {
		t.Fatalf("%d records, %v", len(recs), err)
	}
}

// Someone who only found the address cannot use up the thread's requests.
func TestRequestsWithoutTheKeyDoNotStopTheThread(t *testing.T) {
	l := newLink(t)
	limited := false
	for range rateBurst + 40 {
		res, err := http.Get(l.url + "/v2/rules")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		limited = limited || res.StatusCode == http.StatusTooManyRequests
	}
	if !limited {
		t.Error("requests without a key have no limit")
	}
	if _, err := l.client.Rules(t.Context()); err != nil {
		t.Errorf("the thread was stopped: %v", err)
	}
}

// A thread that moves between repositories stays one session.
func TestAThreadIsOneSession(t *testing.T) {
	l := newLink(t)
	a := question("q1")
	b := question("q2")
	b.Repo = "github.com/acme/other"
	for _, r := range []AskRequest{a, b} {
		if _, err := l.store.ask(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	data := traceLine(t, thread, "one")
	if _, err := l.store.history(t.Context(), l.trace, true, HistoryRequest{Machine: "m1", File: "trace-2026-12-30.jsonl", Data: data}); err != nil {
		t.Fatal(err)
	}
	states, err := constraints.List(Provider)
	if err != nil || len(states) != 1 || states[0].CloudThread.Repo != repo {
		t.Errorf("sessions = %+v, %v", states, err)
	}
}

// An agent that uses the thread's key is not told the names.
func TestRepositoryNamesStayOnTheComputer(t *testing.T) {
	l := newLink(t)
	if err := l.store.ConnectRepo(t.Context(), repo, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	got, err := l.client.Rules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(got); strings.Contains(string(raw), "acme") || strings.Contains(string(raw), "shop") {
		t.Errorf("the answer names a repository: %s", raw)
	}
	if byTag, err := l.client.Rules(t.Context(), got.Connected...); err != nil || len(byTag.Repos) != 0 {
		t.Errorf("a tag opened rules: %+v, %v", byTag, err)
	}
	if own, err := l.client.Rules(t.Context(), repo); err != nil || len(own.Repos) != 1 {
		t.Errorf("the thread's own repository: %+v, %v", own, err)
	}
}

// Different versions are told apart from a computer that is away.
func TestAnotherVersionIsNotAnAbsentComputer(t *testing.T) {
	l := newLink(t)
	get := func(path string) int {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, l.url+path, nil)
		req.Header.Set("Authorization", "Bearer "+l.key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if got := get("/v1/rules"); got != http.StatusUnauthorized {
		t.Errorf("the connector of rc.1 got %d, so it would keep its old rules", got)
	}
	if err := l.client.do(t.Context(), http.MethodGet, "/v9/rules", nil, nil, nil); !errors.Is(err, ErrVersion) {
		t.Errorf("a later version: %v", err)
	}
	for body, version := range map[string]bool{"404 page not found\n": true, "<html>The tunnel is offline</html>": false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(body))
		}))
		c, err := NewClient(srv.URL, "k")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Rules(t.Context()); err == nil || errors.Is(err, ErrVersion) != version {
			t.Errorf("%q: %v", body, err)
		}
		srv.Close()
	}
}

// A repository name becomes folders, so it may not lead out of the link's own.
func TestARepositoryNameStaysInItsOwnFolder(t *testing.T) {
	l := newLink(t)
	threads := filepath.Join(l.store.dir(), "threads")
	before := tree(t, filepath.Dir(filepath.Dir(threads)))
	for _, name := range []string{"../a/b", "github.com/../../code/shop", "github.com/acme/..", "github.com/./shop", "./acme/shop"} {
		q := question("out")
		q.Repo = name
		if _, err := l.client.Ask(t.Context(), q, 0); err == nil {
			t.Errorf("a question from %q was accepted", name)
		}
		if _, err := l.store.history(t.Context(), l.trace, false, HistoryRequest{Machine: "m1", File: "trace-2026-12-30.jsonl", Repo: name}); err == nil {
			t.Errorf("history from %q was accepted", name)
		}
		if err := l.store.ConnectRepo(t.Context(), name, t.TempDir()); err == nil {
			t.Errorf("%q was connected", name)
		}
		if _, err := l.store.scope("s", name); err == nil {
			t.Errorf("%q got a folder", name)
		}
	}
	if after := tree(t, filepath.Dir(filepath.Dir(threads))); !slices.Equal(before, after) {
		t.Errorf("folders were created: %v", after)
	}
	for _, name := range []string{"github.com/acme/shop.js", "github.com/acme/.github", "gitlab.com/a/b/c/d", ""} {
		scope, err := l.store.scope("s", name)
		root, _ := filepath.EvalSymlinks(threads)
		if err != nil || !strings.HasPrefix(scope.Checkout, root+string(filepath.Separator)) {
			t.Errorf("%q: %q, %v", name, scope.Checkout, err)
		}
	}
}

func tree(t *testing.T, root string) (dirs []string) {
	t.Helper()
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	})
	return dirs
}
