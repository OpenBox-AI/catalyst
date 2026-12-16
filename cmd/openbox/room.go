package main

import (
	"fmt"
)

// `openbox room`: how an agent session coordinates with the developer's
// other live sessions in a repository. The agent runs it as a
// shell command and the session's own PreToolUse hook carries it out for
// that session (internal/adapters/common/hookflow/multiplayer_room.go): a
// command line alone cannot tell which session runs it. Reaching this
// function means no hook took the command, so nothing is changed.
func (a *app) runRoom(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(a.stdout, roomHelp)
		return exitOK
	}
	fmt.Fprintln(a.stderr, "openbox room: this command is run by a coding agent inside a governed session, and that session's OpenBox hook carries it out. "+
		"Run here, it changes nothing. To see the room from a terminal, run `openbox session peers`.")
	return exitUsage
}

const roomHelp = `openbox room: coordinate with your other live sessions in this repository

Run by a coding agent inside a governed session; its OpenBox hook carries the
command out for that session and answers with the result.

  openbox room who [PATH...]                      who is on these paths, or every live session's work card
  openbox room claim PATH "what you are doing"    mark a free part of the repository as this session's
  openbox room unclaim PATH                       drop a claim
  openbox room ask SESSION "question"             ask another live session (by the start of its id)
  openbox room reply M-ID "answer" [--release PATH]...   answer a question; --release lets the asker change PATH

From a terminal, ` + "`openbox session peers`" + ` shows the room.`
