package runaway

import (
	"fmt"
	"strings"
	"time"
	"unicode"
)

// Everything an agent is told is fixed wording around measured numbers and two names: the
// command and the program. Both come from the agent's own code, so they are cleaned first and
// can never add a sentence.

// ProgramName is a program's name made safe to show.
func ProgramName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x80 && (unicode.IsLetter(r) || unicode.IsDigit(r)) || strings.ContainsRune("._+-", r) {
			return r
		}
		return '_'
	}, s)
	if len(s) > 40 {
		s = s[:40]
	}
	if s == "" {
		return "unknown"
	}
	return s
}

// CommandText is a command made safe to show: one line, no control characters, no quoting that
// could end the span it is shown in.
func CommandText(s string) string {
	line, rest, more := strings.Cut(strings.TrimSpace(s), "\n")
	line = strings.Map(func(r rune) rune {
		switch {
		case r == '`':
			return '\''
		case r == '\t':
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, line)
	r := []rune(line)
	if len(r) > 120 {
		return string(r[:119]) + "…"
	}
	if more && strings.TrimSpace(rest) != "" {
		return line + " …"
	}
	return line
}

// Message tells the agent what was stopped, what was measured and what to do.
func (i *Incident) Message() string {
	var b strings.Builder
	if i.Why == Processes {
		fmt.Fprintf(&b, "Catalyst stopped `%s` to keep this computer from crashing.", i.Command)
	} else {
		fmt.Fprintf(&b, "Catalyst stopped `%s` because this computer was about to run out of %s.", i.Command, map[string]string{Memory: "memory", Disk: "disk space"}[i.Why])
	}
	b.WriteString(" It is not a random failure, so do not run it again unchanged.\n")
	b.WriteString("What happened: " + i.happened() + "\n")
	b.WriteString("What to do: " + i.todo())
	if i.Left {
		b.WriteString("\nSome of its processes did not end. Tell the developer.")
	}
	if i.State == NeedsYou {
		b.WriteString("\nThis is the second time. Do not run it again in any form: the developer decides in Catalyst, under Settings > Resources. Tell them what you changed, then stop.")
	}
	return b.String()
}

func (i *Incident) happened() string {
	name := ProgramName(i.Program)
	switch i.Why {
	case Processes:
		s := fmt.Sprintf("it grew to %d processes in %s, and %d of them were `%s`.", i.Count, seconds(i.Took), i.Copies, name)
		if i.Line >= 3 {
			s += " Copies were starting more copies."
		}
		return s
	case Memory:
		return fmt.Sprintf("its processes held %s, %s more than %d seconds earlier, while the computer had almost none left. Most of them were `%s`.",
			size(i.MemMB), size(i.GrewMB), int(growWindow/time.Second), name)
	default:
		return fmt.Sprintf("it wrote %s to disk, and only %s was left free.", size(float64(i.WroteB)/(1<<20)), size(float64(i.FreeB)/(1<<20)))
	}
}

func (i *Incident) todo() string {
	switch i.Why {
	case Processes:
		if i.Line >= 3 {
			return "find the code that starts this program and stop it from starting itself. Add a test for that, then run one small case first."
		}
		return "find the code that starts these processes and limit how many run at once. Add a test for that, then run one small case first."
	case Memory:
		return "find what keeps so much in memory, and make it work in smaller parts or fewer at once. Then run one small case first."
	default:
		return "find what writes so much, and make it stop at a limit. Delete only the files that this command made. Then run one small case first."
	}
}

func (i *Incident) refusal(why string) string {
	return fmt.Sprintf("Catalyst stopped `%s` earlier: %s %s\nWhat to do: %s", i.Command, i.happened(), why, i.todo())
}

// RefusedNote explains the error a program gets at the process limit, which names no cause.
func RefusedNote(limit int) string {
	return fmt.Sprintf("Catalyst's process limit refused new processes: a command may add up to %d. \"Resource temporarily unavailable\" came from that limit, not from a system fault. "+
		"Find out why the command starts so many processes, and run fewer at once.", limit)
}

func seconds(d time.Duration) string {
	n := int((d + time.Second/2) / time.Second)
	if n <= 1 {
		return "about a second"
	}
	return fmt.Sprintf("%d seconds", n)
}

func size(mb float64) string {
	if mb >= 1024 {
		return fmt.Sprintf("%.1f GB", mb/1024)
	}
	return fmt.Sprintf("%.0f MB", mb)
}
