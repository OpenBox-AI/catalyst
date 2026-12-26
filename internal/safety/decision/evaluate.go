package decision

type Action string

const (
	Allow      Action = "allow"
	RecordOnly Action = "record"
	Warn       Action = "warn"
	AskJev     Action = "ask_jev"
	Hold       Action = "hold"
	Deny       Action = "deny"
)

var strength = map[Action]int{Allow: 1, RecordOnly: 2, Warn: 3, AskJev: 4, Hold: 5, Deny: 6}

// Index identifies the deciding finding, or -1 for the empty case.
type Verdict struct {
	Action Action `json:"action"`
	RowID  string `json:"row_id"`
	Index  int    `json:"index"`
}

func (a Action) Stops() bool { return a == Hold || a == Deny }

// Evaluate chooses the first matching row per finding and the strongest
// resulting action. Ties use table order, then finding order.
func Evaluate(in Input) Verdict { return EvaluateRows(rows, in) }

func EvaluateRows(table []Row, in Input) Verdict {
	best := Verdict{RowID: "clean", Index: -1, Action: Allow}
	first := len(table)
	for i, f := range in.Findings {
		matched := false
		for k := range table {
			r := &table[k]
			if !r.matches(in, f) {
				continue
			}
			matched = true
			a := r.Enforce // Absent or unknown settings keep fail-closed behavior.
			switch in.Modes[f.Check].Mode {
			case "monitor":
				a = r.Monitor
			case "off":
				a = r.Off
			}
			if a == AskJev {
				a = askAction(in, f, r)
			}
			if a == Hold && r.NoReview != "" && (in.Lane == "mcp" || in.Lane == "hook") {
				a = r.NoReview
			}
			if strength[a] == 0 {
				return Verdict{RowID: "invalid", Index: i, Action: Deny}
			}
			if strength[a] > strength[best.Action] || a == best.Action && k < first {
				best, first = Verdict{RowID: r.ID, Index: i, Action: a}, k
			}
			break
		}
		if !matched {
			return Verdict{RowID: "invalid", Index: i, Action: Deny}
		}
	}
	return best
}
