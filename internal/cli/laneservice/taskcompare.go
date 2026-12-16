package laneservice

import (
	"cmp"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
)

const schedulerNamespace = "http://schemas.microsoft.com/windows/2004/02/mit/task"

type taskElement struct {
	XMLName  xml.Name
	Attrs    []xml.Attr    `xml:",any,attr"`
	Text     string        `xml:",chardata"`
	Children []taskElement `xml:",any"`
}

type taskRepresentation struct {
	principalID, actionContext, sid, descriptor string
	access                                      taskAccess
}

// The ACL validator reduces the allowed ACEs to their effective grants.
type taskAccess struct {
	owner, group string
	inheritance  uint16
}

func unorderedTaskGroup(path string) bool {
	switch path {
	case "Task", "Task/RegistrationInfo", "Task/Principals/Principal", "Task/Settings", "Task/Settings/IdleSettings", "Task/Settings/RestartOnFailure":
		return true
	}
	return false
}

// Defaults and unordered groups are defined by the Task Scheduler XSD. Leave
// other nodes, attributes, and ordered collections (especially Actions) intact.
var taskDefaults = map[string]string{
	"Task/Principals/Principal/LogonType":      "InteractiveToken",
	"Task/Principals/Principal/RunLevel":       "LeastPrivilege",
	"Task/Triggers/LogonTrigger/Enabled":       "true",
	"Task/Settings/AllowHardTerminate":         "true",
	"Task/Settings/AllowStartOnDemand":         "true",
	"Task/Settings/RunOnlyIfNetworkAvailable":  "false",
	"Task/Settings/Hidden":                     "false",
	"Task/Settings/RunOnlyIfIdle":              "false",
	"Task/Settings/WakeToRun":                  "false",
	"Task/Settings/Priority":                   "7",
	"Task/Settings/MultipleInstancesPolicy":    "IgnoreNew",
	"Task/Settings/IdleSettings/RestartOnIdle": "false",
	"Task/Settings/IdleSettings/Duration":      "PT10M",
	"Task/Settings/IdleSettings/WaitTimeout":   "PT1H",
}

func (e *taskElement) normalize(path string, state *taskRepresentation) (omit bool, err error) {
	if e.XMLName.Space != schedulerNamespace {
		return false, errors.New("unexpected Windows task namespace")
	}
	attrs := e.Attrs[:0]
	for _, a := range e.Attrs {
		switch {
		case a.Name == (xml.Name{Local: "xmlns"}) || a.Name.Space == "xmlns":
		case path == "Task/Principals/Principal" && a.Name == (xml.Name{Local: "id"}):
			state.principalID = a.Value
		case path == "Task/Actions" && a.Name == (xml.Name{Local: "Context"}):
			state.actionContext = a.Value
		default:
			attrs = append(attrs, a)
		}
	}
	e.Attrs = attrs
	slices.SortFunc(e.Attrs, func(a, b xml.Attr) int {
		return cmp.Or(strings.Compare(a.Name.Space, b.Name.Space), strings.Compare(a.Name.Local, b.Name.Local))
	})
	if strings.TrimSpace(e.Text) == "" {
		e.Text = ""
	}
	if len(e.Children) == 0 && len(e.Attrs) == 0 {
		switch path {
		case "Task/RegistrationInfo/SecurityDescriptor":
			if state.descriptor != "" || e.Text == "" {
				return false, errors.New("invalid Windows task security descriptor")
			}
			state.descriptor = e.Text
			return true, nil
		case "Task/Principals/Principal/UserId":
			e.Text = taskSID(e.Text)
			state.sid = e.Text
		case "Task/Triggers/LogonTrigger/UserId":
			e.Text = taskSID(e.Text)
		case "Task/Settings/Enabled":
			// Checked separately against the requested operating state.
			return e.Text == "true" || e.Text == "false", nil
		}
		v, ok := taskDefaults[path]
		return ok && e.Text == v, nil
	}
	if e.Text != "" && len(e.Children) != 0 {
		return false, errors.New("mixed content in Windows task definition")
	}
	// Each child of an xs:all group occurs at most once, even if its
	// value would otherwise disappear during default normalization.
	unordered := unorderedTaskGroup(path)
	seen := make(map[xml.Name]bool)
	children := e.Children[:0]
	for i := range e.Children {
		child := &e.Children[i]
		if unordered {
			if seen[child.XMLName] {
				return false, fmt.Errorf("duplicate Windows task field in %s", path)
			}
			seen[child.XMLName] = true
		}
		omit, err := child.normalize(path+"/"+child.XMLName.Local, state)
		if err != nil {
			return false, err
		}
		if !omit {
			children = append(children, *child)
		}
	}
	e.Children = children
	if unordered {
		slices.SortStableFunc(e.Children, func(a, b taskElement) int { return strings.Compare(a.XMLName.Local, b.XMLName.Local) })
	}
	return false, nil
}

func normalizeTaskDefinition(body string) (taskElement, taskRepresentation, error) {
	var root taskElement
	var state taskRepresentation
	d := taskXMLDecoder(body)
	if len(body) > 128*1024 || d.Decode(&root) != nil || root.XMLName.Local != "Task" {
		return root, state, errors.New("invalid Windows task definition")
	}
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return root, state, err
		}
		if _, ok := tok.(xml.Comment); ok {
			continue
		}
		if data, ok := tok.(xml.CharData); !ok || strings.TrimSpace(string(data)) != "" {
			return root, state, errors.New("unexpected data after Windows task definition")
		}
	}
	_, err := root.normalize("Task", &state)
	if err == nil && state.actionContext != "" && state.actionContext != state.principalID {
		err = errors.New("Windows task action context does not reference its principal")
	}
	if err == nil && state.descriptor != "" {
		state.access, err = platformTaskAccess(state.descriptor, state.sid)
	}
	return root, state, err
}

func (e taskElement) difference(other taskElement, path string) string {
	if e.XMLName != other.XMLName || e.Text != other.Text || !slices.Equal(e.Attrs, other.Attrs) || len(e.Children) != len(other.Children) {
		return path
	}
	for i, child := range e.Children {
		if diff := child.difference(other.Children[i], path+"/"+child.XMLName.Local); diff != "" {
			return diff
		}
	}
	return ""
}

func compareTaskXML(a, b string) error {
	left, l, err := normalizeTaskDefinition(a)
	if err != nil {
		return err
	}
	right, r, err := normalizeTaskDefinition(b)
	if err != nil {
		return err
	}
	// A prospective definition can omit its DACL because registration supplies
	// it separately. Two recorded descriptors must also agree on ownership and inheritance.
	if l.descriptor != "" && r.descriptor != "" && l.access != r.access {
		return errors.New("Windows task ownership or DACL inheritance protection changed")
	}
	if field := left.difference(right, "Task"); field != "" {
		return fmt.Errorf("Windows task field %s differs", field)
	}
	return nil
}

func equivalentTaskXML(a, b string) bool { return compareTaskXML(a, b) == nil }
