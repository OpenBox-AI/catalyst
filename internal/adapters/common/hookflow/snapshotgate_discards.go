package hookflow

import (
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

// discardCommands are the git command lines of the discarding calls in the
// shell command, by the directory each runs in. The snapshot resolves what they
// are expected to leave in the work tree from them (snapshot.Outcome), and a
// revision such as HEAD~1 is resolved when the snapshot is taken, before the
// command runs. So nothing is returned when another call of the command can move
// HEAD or the index first (add, commit and stash are the ones a covered command
// may hold): the revision would then mean something else when git reaches it.
func (r *safetyRun) discardCommands() map[string][][]string {
	in := r.checkInput()
	cmd, ok := shellcmd.FromToolInput(in.Input)
	if !ok {
		return nil
	}
	p := shellcmd.Parse(cmd, in.Cwd, in.Home)
	out := map[string][][]string{}
	for _, c := range p.Calls {
		if c.Name != "git" || len(c.Operands) == 0 {
			continue
		}
		switch c.Operands[0] {
		case "reset", "checkout", "restore", "rm", "clean":
			out[c.Cwd] = append(out[c.Cwd], c.Argv)
		case "add", "commit", "stash":
			return nil
		}
	}
	return out
}
