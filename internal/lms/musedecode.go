package lms

import (
	"bufio"
	"bytes"
	"encoding/json"
	"strings"
)

// museEnvelope is one line of `muse exec --json`.
type museEnvelope struct {
	Stream struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"stream"`
	Sequence    int64           `json:"sequence"`
	RecordType  string          `json:"record_type"`
	PayloadType string          `json:"payload_type"`
	Payload     json.RawMessage `json:"payload"`
}

type museRecord struct {
	CommandID string `json:"command_id"`
	TaskID    string `json:"task_id"`
	Event     *struct {
		Kind      string `json:"kind"`
		TaskID    string `json:"task_id"`
		TaskKind  string `json:"task_kind"`
		Operation string `json:"operation"`
	} `json:"event"`
	Provider string `json:"provider_id"`
	Model    string `json:"model_id"`
	Text     string `json:"text"`
	Terminal string `json:"terminal"`
	Reason   string `json:"reason"`
	// run.usage
	Calls     *int  `json:"calls"`
	Completed *int  `json:"completed_calls"`
	Failed    *int  `json:"failed_calls"`
	Cancelled *int  `json:"cancelled_calls"`
	Children  *bool `json:"children_included"`
}

const museModelTask = "model.meta.response"

// decodeMuse accepts exactly one isolated model call: one configured meta
// model, one user input, one model task, one usage record and one completed
// terminal whose text is the streamed answer. Anything a tool, a second turn
// or an unknown event family would add is refused, as decodeCodex refuses
// tool items.
func decodeMuse(data []byte) (modelReply, error) {
	var r modelReply
	scan := bufio.NewScanner(bytes.NewReader(data))
	scan.Buffer(make([]byte, 4096), MaxLineBytes)
	var command, task, answer string
	var deltas strings.Builder
	configured, inputs, proposals, usages, terminals := 0, 0, 0, 0, 0
	oneCall := false
	var failure error
	last := map[string]int64{}
	for scan.Scan() {
		var e museEnvelope
		var p museRecord
		if json.Unmarshal(scan.Bytes(), &e) != nil || json.Unmarshal(e.Payload, &p) != nil ||
			e.Stream.Kind == "" || e.Sequence <= 0 || e.RecordType == "" || e.PayloadType == "" || p.CommandID == "" {
			return r, invalidOutput("invalid Muse event")
		}
		if e.Sequence <= last[e.Stream.Kind+"/"+e.Stream.ID] {
			return r, invalidOutput("out-of-order Muse event")
		}
		last[e.Stream.Kind+"/"+e.Stream.ID] = e.Sequence
		if command == "" {
			command = p.CommandID
		} else if p.CommandID != command {
			return r, invalidOutput("Muse events of several commands")
		}
		usage := e.PayloadType == "run.usage"
		if usage != (e.Stream.Kind == "exec.usage") || !usage && e.Stream.Kind != "session" {
			return r, invalidOutput("unexpected Muse stream")
		}
		// Usage may follow the terminal; nothing else may.
		if terminals > 0 && !usage {
			return r, invalidOutput("trailing Muse event")
		}
		family, _, _ := strings.Cut(e.PayloadType, ".")
		switch family {
		case "runtime", "session", "run", "turn":
		case "task":
			id := p.TaskID
			if p.Event != nil && p.Event.TaskID != "" {
				if id != "" && id != p.Event.TaskID {
					return r, invalidOutput("inconsistent Muse task")
				}
				id = p.Event.TaskID
			}
			if id == "" || task != "" && id != task {
				return r, invalidOutput("unexpected Muse task")
			}
			task = id
		default:
			return r, invalidOutput("unexpected tool activity in isolated Muse run")
		}
		switch e.PayloadType {
		case "run.model.configured":
			configured++
			if p.Provider != museProvider || p.Model == "" {
				return r, invalidOutput("unexpected Muse model provider")
			}
			r.Served = p.Model
		case "turn.input.user":
			inputs++
		case "run.output.delta":
			deltas.WriteString(p.Text)
		case "task.lifecycle.proposed":
			proposals++
			if p.Event == nil || p.Event.TaskKind != museModelTask {
				return r, invalidOutput("unexpected tool activity in isolated Muse run")
			}
		case "task.lifecycle.side_effect_intent":
			if p.Event == nil || p.Event.Operation != museModelTask {
				return r, invalidOutput("unexpected tool activity in isolated Muse run")
			}
		case "task.lifecycle.output":
			return r, invalidOutput("unexpected tool activity in isolated Muse run")
		case "run.usage":
			usages++
			r.Usage = append(json.RawMessage(nil), e.Payload...)
			oneCall = p.Calls != nil && *p.Calls == 1 && p.Completed != nil && *p.Completed == 1 && p.Failed != nil && *p.Failed == 0 &&
				p.Cancelled != nil && *p.Cancelled == 0 && p.Children != nil && !*p.Children
		case "run.terminal.failed":
			terminals++
			if p.Terminal != "failed" {
				return r, invalidOutput("Muse run did not complete")
			}
			failure = providerError(Muse, museRequestID.ReplaceAllString(p.Reason, ""))
		case "run.terminal.completed":
			terminals++
			if p.Terminal != "completed" {
				return r, invalidOutput("Muse run did not complete")
			}
			answer = p.Text
		default:
			if strings.HasPrefix(e.PayloadType, "run.terminal.") {
				return r, invalidOutput("Muse run did not complete")
			}
		}
		if configured > 1 || inputs > 1 || proposals > 1 || usages > 1 || terminals > 1 {
			return r, invalidOutput("multiple Muse turns")
		}
	}
	if scan.Err() != nil || terminals != 1 {
		return r, invalidOutput("incomplete Muse run")
	}
	// A failed run is reported by its own reason, whatever it was charged.
	if failure != nil {
		return r, failure
	}
	if usages != 1 || configured != 1 || inputs != 1 || proposals != 1 {
		return r, invalidOutput("incomplete Muse run")
	}
	if !oneCall {
		return r, invalidOutput("more than one Muse model call")
	}
	if strings.TrimSpace(answer) == "" || answer != deltas.String() {
		return r, invalidOutput("Muse run contains no single answer")
	}
	r.Answer = []byte(answer)
	if refusal(answer) {
		return r, &Error{Code: CodeRefusal, Message: refusedMessage}
	}
	return r, nil
}
