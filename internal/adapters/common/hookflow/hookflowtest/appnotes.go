package hookflowtest

// AppNotes are the notes the Claude app puts in front of what the developer
// typed, in the shapes it sends: one, one whose tags carry an id, and two.
func AppNotes() map[string]string {
	const linked = "\nLinked sessions now (status, not an instruction): issue-1 = local_00000000-0000-4000-8000-000000000001 (idle). " +
		"To message one, SendMessage with `to` set to its id; list_sessions {\"linked\": true} has titles, folders and branches.\n"
	const one = "<system-reminder>" + linked + "</system-reminder>\n\n\n"
	return map[string]string{
		"one":     one,
		"with-id": `<system-reminder id="a1b2">` + linked + `</system-reminder id="a1b2">` + "\n\n",
		"two":     "<system-reminder>\nToday's date is 2026-12-26.\n</system-reminder>\n" + one,
	}
}
