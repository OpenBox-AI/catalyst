package laneservice

import (
	"encoding/xml"
	"errors"
	"io"
	"strings"
)

func taskXMLForExecutable(home, label, name, sid, executable string) string {
	return `<?xml version="1.0" encoding="UTF-16"?><Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task"><RegistrationInfo><Description>` + xmlEscape(taskMarker(name)) + `</Description><URI>\` + name + `</URI></RegistrationInfo><Triggers><LogonTrigger><Enabled>true</Enabled><UserId>` + sid + `</UserId></LogonTrigger></Triggers><Principals><Principal id="Owner"><UserId>` + sid + `</UserId><LogonType>InteractiveToken</LogonType><RunLevel>LeastPrivilege</RunLevel></Principal></Principals><Settings><MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy><DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries><StopIfGoingOnBatteries>false</StopIfGoingOnBatteries><AllowHardTerminate>true</AllowHardTerminate><StartWhenAvailable>true</StartWhenAvailable><RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable><IdleSettings><StopOnIdleEnd>false</StopOnIdleEnd><RestartOnIdle>false</RestartOnIdle></IdleSettings><AllowStartOnDemand>true</AllowStartOnDemand><Enabled>true</Enabled><Hidden>false</Hidden><RunOnlyIfIdle>false</RunOnlyIfIdle><ExecutionTimeLimit>PT0S</ExecutionTimeLimit><Priority>7</Priority><RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure></Settings><Actions Context="Owner"><Exec><Command>` + xmlEscape(executable) + `</Command><Arguments>` + xmlEscape(WindowsTaskArgs(WindowsTaskPath(home, label))) + `</Arguments><WorkingDirectory>` + xmlEscape(home) + `</WorkingDirectory></Exec></Actions></Task>`
}
func taskMarker(name string) string { return "OpenBox per-user lane v1: " + name }

// Scheduler XML arrives as a decoded JSON string: its UTF-16 declaration
// describes the COM BSTR, while the string's bytes are now UTF-8.
func taskXMLDecoder(body string) *xml.Decoder {
	d := xml.NewDecoder(strings.NewReader(body))
	d.CharsetReader = func(charset string, r io.Reader) (io.Reader, error) {
		if strings.EqualFold(charset, "UTF-16") {
			return r, nil
		}
		return nil, errors.New("unsupported task XML encoding")
	}
	return d
}

// Journal definitions are untrusted input too: recovery never registers a
// different executable, identity, elevation level, action or trigger.
func validateTaskXML(body, home, label, name, sid string) error {
	var doc struct {
		XMLName      xml.Name
		Registration struct {
			Description        string
			URI                string
			SecurityDescriptor *string
		} `xml:"RegistrationInfo"`
		Principals []struct {
			UserID    string `xml:"UserId"`
			LogonType string
			RunLevel  string
			ID        string `xml:"id,attr"`
		} `xml:"Principals>Principal"`
		Actions struct {
			Context string `xml:"Context,attr"`
			Exec    []struct{ Command, Arguments, WorkingDirectory string }
		}
		Triggers []struct {
			UserID string `xml:"UserId"`
		} `xml:"Triggers>LogonTrigger"`
	}
	if len(body) > 128*1024 || taskXMLDecoder(body).Decode(&doc) != nil {
		return errors.New("invalid Windows task definition")
	}
	if doc.XMLName.Local != "Task" || doc.XMLName.Space != schedulerNamespace || doc.Registration.Description != taskMarker(name) || doc.Registration.URI != "\\"+name || len(doc.Principals) != 1 || len(doc.Actions.Exec) != 1 || len(doc.Triggers) != 1 {
		return errors.New("Windows task is not an owned lane definition")
	}
	p := doc.Principals[0]
	a := doc.Actions.Exec[0]
	switch {
	case taskSID(p.UserID) != sid:
		return errors.New("Windows task principal account does not match this user")
	case taskSID(doc.Triggers[0].UserID) != sid:
		return errors.New("Windows task logon trigger account does not match this user")
	// The Scheduler protocol supplies these defaults when the elements are absent.
	case p.LogonType != "" && p.LogonType != "InteractiveToken":
		return errors.New("Windows task logon type is not interactive")
	case p.RunLevel != "" && p.RunLevel != "LeastPrivilege":
		return errors.New("Windows task run level is not least privilege")
	case doc.Actions.Context != "" && doc.Actions.Context != p.ID:
		return errors.New("Windows task action context does not reference its principal")
	case !windowsSamePath(a.Command, windowsStableExecutable(home)) && !windowsSamePath(a.Command, windowsLaneExecutable(home)):
		return errors.New("Windows task action does not use an installed OpenBox runtime")
	case a.Arguments != WindowsTaskArgs(WindowsTaskPath(home, label)):
		return errors.New("Windows task action arguments do not match its lane")
	case !windowsSamePath(a.WorkingDirectory, home):
		return errors.New("Windows task action working directory does not match this user")
	}
	if sd := doc.Registration.SecurityDescriptor; sd != nil {
		if _, err := platformTaskAccess(*sd, sid); err != nil {
			return err
		}
	}
	dec := taskXMLDecoder(body)
	var path []string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return errors.New("invalid Windows task XML")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if len(path) > 0 && ((path[len(path)-1] == "Actions" && t.Name.Local != "Exec") || (path[len(path)-1] == "Triggers" && t.Name.Local != "LogonTrigger") || (path[len(path)-1] == "Principals" && t.Name.Local != "Principal")) {
				return errors.New("Windows task contains an unowned action, trigger or principal")
			}
			if (strings.Join(path, "/") == "Task/Principals/Principal" && t.Name.Local == "GroupId") ||
				t.Name.Space != doc.XMLName.Space {
				return errors.New("Windows task contains an unsupported identity or namespace")
			}
			path = append(path, t.Name.Local)
		case xml.EndElement:
			path = path[:len(path)-1]
		}
	}
	return nil
}

// Preserve unresolved names as distinct values so they cannot match a SID.
var lookupTaskSID = platformLookupTaskSID

func taskSID(user string) string {
	if user == "" || strings.HasPrefix(user, "S-1-") {
		return user
	}
	if sid := lookupTaskSID(user); sid != "" {
		return sid
	}
	return user
}

// The caller has checked ownership and the XML schema. Update exactly the
// one command value so Scheduler settings and optional XML survive migration.
func retargetWindowsTask(body, target string) (string, bool, error) {
	d := taskXMLDecoder(body)
	var path []string
	start, end := 0, 0
	var command string
	for {
		offset := int(d.InputOffset())
		token, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", false, err
		}
		switch t := token.(type) {
		case xml.StartElement:
			path = append(path, t.Name.Local)
			if strings.Join(path, "/") != "Task/Actions/Exec/Command" {
				continue
			}
			if end != 0 || d.DecodeElement(&command, &t) != nil {
				return "", false, errors.New("Windows task action command is ambiguous")
			}
			start, end = offset, int(d.InputOffset())
			path = path[:len(path)-1]
		case xml.EndElement:
			path = path[:len(path)-1]
		}
	}
	if end == 0 {
		return "", false, errors.New("Windows task action command is missing")
	}
	if windowsSamePath(command, target) {
		return body, false, nil
	}
	return body[:start] + "<Command>" + xmlEscape(target) + "</Command>" + body[end:], true, nil
}
