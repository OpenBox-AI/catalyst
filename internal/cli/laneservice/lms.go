package laneservice

// LMSLabel is the local model service's launchd label.
const LMSLabel = "ai.openbox.lms"

// LMSBinary is the helper's file name, installed beside `openbox`.
const LMSBinary = "openbox-lms"

// LegacyLMS identifies the LaunchAgent to unload during migration or uninstall.
func LegacyLMS() Spec { return Spec{Label: LMSLabel, LogFile: "lms.log"} }
