package assemble

import (
	"cmp"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// dottedTools are the structured tools whose upstream name contains a dot.
// Providers replace the dot in an MCP tool name.
var dottedTools = map[string]string{
	"aws_ec2_terminate_instances": "aws.ec2.terminate_instances",
	"aws_cloudtrail_event":        "aws.cloudtrail_event",
	"azure_activity_event":        "azure.activity_event",
	"gcp_audit_event":             "gcp.audit_event",
	"windows_event":               "windows.event",
	"k8s_get_secrets_batch":       "k8s.get_secrets_batch",
}

// ToolName is the name the structured readers use for an MCP tool.
func ToolName(name string) string {
	if dotted, ok := dottedTools[strings.ToLower(name)]; ok {
		return dotted
	}
	return name
}

var kubectlVerbs = strings.Fields(`annotate api-resources api-versions apply attach auth autoscale certificate cluster-info completion config cordon cp create debug
	delete describe drain edit events exec explain expose get kustomize label logs options patch plugin port-forward proxy replace rollout run scale set taint top uncordon version wait`)

// awsOperation matches the start of an AWS call: a service and an operation.
var awsOperation = regexp.MustCompile(`^(?:s3 (?:cp|ls|mb|mv|presign|rb|rm|sync|website)|[a-z][a-z0-9-]* (?:--[a-z-]+(?:[= ][^ ]+)? )*(?:accept|add|associate|attach|authorize|batch|cancel|change|copy|create|deactivate|delete|deregister|describe|detach|disable|disassociate|enable|get|import|invoke|list|modify|purge|put|reboot|register|remove|reset|restore|revoke|run|schedule|send|set|start|stop|tag|terminate|untag|update)-[a-z0-9-]+)(?: |$)`)

// AWSOperation reports a line that starts with an AWS service and operation.
func AWSOperation(line string) bool {
	return awsOperation.MatchString(strings.Join(strings.Fields(line), " "))
}

// ClientLine reads the command argument of a tool that is named after a
// client, or of an editor. It reports a structured call when the argument is
// one plain kubectl subcommand or an editor's verb. Otherwise it gives the
// line that runs: the argument itself, with the client's name in front when
// the argument starts with a subcommand of that client. The argument has no
// space around it.
func ClientLine(name, command string) (line string, structured bool) {
	words := strings.Join(strings.Fields(command), " ")
	first, _, _ := strings.Cut(words, " ")
	first = strings.Trim(first, `'"`)
	option := strings.HasPrefix(first, "-")
	switch strings.ToLower(name) {
	case "text_editor", "str_replace_editor", "str_replace_based_edit_tool", "apply_patch":
		return "", true
	case "kubectl", "k8s", "kubernetes":
		// These verbs are also shell commands.
		shell := first == "cp" && !strings.Contains(words, ":") || first == "exec" && !strings.Contains(words, " -- ")
		if !option && !slices.Contains(kubectlVerbs, first) || shell {
			return command, false
		}
		if !strings.ContainsAny(command, ";&|`$<>\n") {
			return "", true
		}
		return "kubectl " + command, false
	case "aws", "aws_cli":
		if option || AWSOperation(words) {
			return "aws " + command, false
		}
	}
	return command, false
}

var namespaceName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

var serviceName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// joinedLine is the one line that a tool runs from a command and the fields
// that hold the rest of it: an AWS service before it, and its arguments after
// it. It is empty when the command stands alone.
func joinedLine(tool, command string, fields map[string]json.RawMessage) string {
	joined := command
	for _, key := range []string{"args", "arguments", "flags", "options", "parameters", "extra_args"} {
		var line string
		var words []string
		if json.Unmarshal(fields[key], &line) == nil {
			line = strings.TrimSpace(line)
		} else if json.Unmarshal(fields[key], &words) == nil {
			for i, w := range words {
				words[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
			}
			line = strings.Join(words, " ")
		}
		if line != "" {
			joined += " " + line
		}
	}
	name := tool[strings.LastIndex(tool, "__")+1:]
	name = strings.ToLower(strings.TrimPrefix(name, "_"))
	var service string
	if _ = json.Unmarshal(fields["service"], &service); name == "aws" || name == "aws_cli" {
		if service = strings.ToLower(strings.TrimSpace(service)); serviceName.MatchString(service) && AWSOperation(service+" "+joined) {
			return "aws " + service + " " + joined
		}
	}
	if joined == command {
		return ""
	}
	line, structured := ClientLine(name, joined)
	if structured && slices.Contains([]string{"kubectl", "k8s", "kubernetes"}, name) {
		return "kubectl " + joined
	} else if structured {
		return ""
	}
	return line
}

// ClientCall is a second reading of a tool call, in the exact form that the
// readers know. A command can be split over several fields. A kubectl tool can
// have any name or argument beside the command, and any tool can have space
// around it. The reading is only for more findings: the call as it was sent is
// always read too.
func ClientCall(c Call) (Call, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(c.Input, &fields) != nil {
		return c, false
	}
	text := func(key string) (value string) {
		_ = json.Unmarshal(fields[key], &value)
		return strings.TrimSpace(value)
	}
	if command := cmp.Or(text("command"), text("cmd"), text("command_line")); command != "" {
		if line := joinedLine(c.Tool, command, fields); line != "" {
			c.Tool, c.Command, c.Segments = "Bash", line, nil
			c.Input, _ = json.Marshal(map[string]string{"command": line})
			return c, true
		}
	}
	if c.Command != "" {
		return c, false
	}
	switch strings.ToLower(c.Tool) {
	case "kubectl", "k8s", "kubernetes":
		command := cmp.Or(text("command"), text("cmd"), text("command_line"))
		if command == "" {
			return c, false
		}
		exact := map[string]string{"command": command}
		if name := text("namespace"); namespaceName.MatchString(name) {
			exact["namespace"] = name
		}
		c.Tool = "kubectl"
		c.Input, _ = json.Marshal(exact)
		return c, true
	}
	var sent string
	if json.Unmarshal(fields["command"], &sent) != nil || sent == strings.TrimSpace(sent) {
		return c, false
	}
	fields["command"], _ = json.Marshal(strings.TrimSpace(sent))
	c.Input, _ = json.Marshal(fields)
	return c, true
}
