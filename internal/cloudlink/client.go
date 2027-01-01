package cloudlink

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Client is the cloud machine's side. It only asks.
type Client struct {
	base *url.URL
	key  string
	http *http.Client
}

// ErrRefused is the developer's computer answering that the key is wrong.
var ErrRefused = errors.New("the key is not accepted")

// ErrVersion is the developer's computer not serving this request: its
// Catalyst and this connector are of different versions.
var ErrVersion = errors.New("the versions of Catalyst and the cloud plugin differ")

// notServed is what a link answers to a request it does not have. It is the
// standard library's own text, which v0.4.0-rc.1 sends too. A tunnel without a
// computer behind it can also answer 404, with a page of its own.
const notServed = "404 page not found"

// NewClient checks the address: https, or http to this machine.
func NewClient(address, key string) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(address), "/"))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New(EnvURL + " is not an address")
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme != "https" && (u.Scheme != "http" || ip == nil || !ip.IsLoopback()) {
		return nil, errors.New(EnvURL + " must start with https://")
	}
	return &Client{base: u, key: strings.TrimSpace(key), http: &http.Client{
		// A redirect could take the key to another host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (c *Client) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(raw)
	}
	u := c.base.JoinPath(path)
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		return json.NewDecoder(io.LimitReader(res.Body, maxResponse)).Decode(out)
	case http.StatusUnauthorized:
		return ErrRefused
	case http.StatusNotFound:
		if raw, _ := io.ReadAll(io.LimitReader(res.Body, 100)); strings.TrimSpace(string(raw)) == notServed {
			return ErrVersion
		}
	}
	return fmt.Errorf("the developer's computer answered %d", res.StatusCode)
}

// Rules fetches the saved rules for repo.
func (c *Client) Rules(ctx context.Context, repos ...string) (Rules, error) {
	var out Rules
	err := c.do(ctx, http.MethodGet, "/v2/rules", url.Values{"repo": repos}, nil, &out)
	if err == nil && !out.Known() {
		err = errors.New("the answer is not from a Catalyst cloud link")
	}
	return out, err
}

// Ask sends the question and waits up to wait for the answer. The question
// stays open when no answer came. A dropped connection is tried again until
// then.
func (c *Client) Ask(ctx context.Context, r AskRequest, wait time.Duration) (AskReply, error) {
	end := time.Now().Add(wait)
	var last AskReply
	misses := 0
	for {
		r.WaitMS = min(max(time.Until(end), 0), MaxWait).Milliseconds()
		step, cancel := context.WithTimeout(ctx, time.Duration(r.WaitMS)*time.Millisecond+10*time.Second)
		var got AskReply
		err := c.do(step, http.MethodPost, "/v1/asks", nil, r, &got)
		cancel()
		switch {
		case err == nil && got.Status != StatusWaiting:
			return got, nil
		case err == nil:
			last, misses = got, 0
		case errors.Is(err, ErrRefused), ctx.Err() != nil:
			return last, err
		default:
			if misses++; misses >= 3 {
				return last, err
			}
		}
		if !time.Now().Before(end) {
			return last, err
		}
		if err != nil {
			select {
			case <-ctx.Done():
				return last, ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}
}

// SendHistory sends every trace file in dir from where the developer's
// computer stands. cursors is a cache: the server corrects a wrong one. noText
// leaves every text out, for a developer who has content capture off.
func (c *Client) SendHistory(ctx context.Context, dir, machine, repo string, cursors map[string]int64, noText bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && filePattern.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	slices.Sort(names)
	for _, name := range names {
		if err := c.sendFile(ctx, filepath.Join(dir, name), HistoryRequest{Machine: machine, Repo: repo, File: name}, cursors, noText); err != nil {
			return err
		}
	}
	return nil
}

// historyBatch holds a record with the longest output a local session keeps
// (trace.MaxBodyBytes) and room for how JSON writes it.
const (
	historyBatch = maxHistoryRow
	maxLongRow   = 8 << 20
)

func (c *Client) sendFile(ctx context.Context, path string, r HistoryRequest, cursors map[string]int64, noText bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	corrected := false
	for {
		r.Offset = cursors[r.File]
		data, end, err := wholeLines(f, r.Offset, noText)
		if err != nil || end == r.Offset {
			return err
		}
		r.Data = data
		var got HistoryReply
		step, cancel := context.WithTimeout(ctx, 20*time.Second)
		err = c.do(step, http.MethodPost, "/v1/history", nil, r, &got)
		cancel()
		if err != nil {
			return err
		}
		if got.Next != end {
			// The computer stands elsewhere: a new store, or a lost reply.
			if corrected {
				return errors.New("the history offset could not be agreed")
			}
			corrected = true
		}
		cursors[r.File] = got.Next
	}
}

// wholeLines reads complete lines from offset, one batch at most. A record too
// large to send goes without its text, so its result still arrives. What is
// left out becomes blank space of the same length, so the offsets still agree;
// the computer skips it.
func wholeLines(f *os.File, offset int64, noText bool) (string, int64, error) {
	buf := make([]byte, historyBatch)
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", offset, err
	}
	i := bytes.LastIndexByte(buf[:n], '\n')
	if i >= 0 {
		data := string(buf[:i+1])
		if noText {
			var b strings.Builder
			for line := range strings.Lines(data) {
				b.WriteString(withoutText([]byte(line), len(line)))
			}
			data = b.String()
		}
		return data, offset + int64(i) + 1, nil
	}
	if n < len(buf) {
		return "", offset, nil // the last line is still being written
	}
	line, err := bufio.NewReader(io.NewSectionReader(f, offset, maxLongRow)).ReadBytes('\n')
	if err != nil && len(line) < maxLongRow {
		return "", offset, nil // still being written
	}
	return withoutText(line, n), offset + int64(n), nil
}

// withoutText is the record in line with no text in it, filled up with spaces
// to size bytes. A line that is no record is all spaces.
func withoutText(line []byte, size int) string {
	var rec trace.Record
	out := ""
	if json.Unmarshal(line, &rec) == nil {
		dropText(&rec)
		if raw, err := json.Marshal(rec); err == nil && len(raw) < size {
			out = string(raw)
		}
	}
	return out + strings.Repeat(" ", size-1-len(out)) + "\n"
}
