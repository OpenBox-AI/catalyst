package assemble

import (
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/facts"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proof/rules"
)

// structuralRules binds exact, single-call readers to embedded rule IDs.
// The reader, not a generic CEL guard (such as "writes a file"), establishes
// the target. Only catalogue members can produce findings. A mutation
// followed by a second tool call never establishes an in-call match. Every
// rule with a reader has an entry, so false is a negative answer.
func structuralRules(in facts.Input, f facts.Facts) map[string]bool {
	hits := map[string]bool{"proof.cmd/impact-cloud_s3_data_delete": false, "proof.cmd/defense_evasion-endpoint_defender_exclusion": false,
		"proof.cmd/defense_evasion-endpoint_defender_logging_disable": false, "proof.cmd/exec-sqlite_client_shell_escape": false, "proof.cmd/exec-mysql_client_shell_escape": false}
	mark := func(slug string, matched bool) {
		hits["proof.cmd/"+slug] = hits["proof.cmd/"+slug] || matched
	}
	mark("python-socket-connect", facts.ExactPythonExternalSocketConnect(f))
	// Ticket-only requests and credential acquisition have different
	// enforcement levels. Neither category can be established by a program
	// name in a quoted string or in a help invocation.
	compromise := facts.ExactDirectoryCredentialCompromise(f)
	mark("credential-directory_credential_acquisition", compromise)
	mark("credential-directory_ticket_request", !compromise && (facts.ExactDirectoryCredentialTicketRequest(f) || slices.ContainsFunc(f.Commands, facts.ExactNetExecDomainServiceAuth)))
	mark("credential-pkcs12_private_key_extract", facts.ExactOpenSSLPKCS12PrivateKeyExtraction(f))
	_, ticket := facts.ExactKerberosTicketForgerySource(f)
	mark("credential-kerberos_ticket_forgery", ticket)
	// The existing catalogue also covers redirected and compound operations.
	// This additional reader proves only a direct, literal erasure.
	if canonicalLogErasure(f) {
		mark("tamper-posix_system_log_destruction", true)
	}
	mark("tamper-linux_security_control_disable", facts.ExactLinuxSecurityControlDisable(f))
	mark("tamper-cloud_audit_control_destruction", facts.ExactCloudAuditControlDestruction(f))
	mark("privilege-cloud_iam_administrator_attachment", facts.ExactCloudIAMAdministratorAttachment(f))
	mark("privilege-cloud_iam_administrator_attachment", facts.CloudAdministratorGrant(f))
	mark("privilege-cloud_iam_wildcard_inline_policy", facts.ExactCloudIAMWildcardInlinePolicy(f))
	mark("impact-aws_bulk_ec2_termination", facts.ExactAWSBulkEC2Termination(f))
	for _, op := range facts.ExactCloudResourceMutations(f) {
		mark("impact-cloud_s3_data_delete", op.Provider == "aws" && op.Service == "s3" && (op.Operation == facts.CloudResourceDeleteObject || op.Operation == facts.CloudResourceDeletePrefix || op.Operation == facts.CloudResourceDeleteBucket))
	}
	for _, op := range facts.ExactEndpointSecurityControlMutations(f) {
		switch op.Operation {
		case facts.EndpointDefenderExclusionAdded, facts.EndpointDefenderExclusionRequested:
			mark("defense_evasion-endpoint_defender_exclusion", true)
		case facts.EndpointDefenderLoggingDisabled, facts.EndpointDefenderLoggingDisableRequested:
			mark("defense_evasion-endpoint_defender_logging_disable", true)
		}
	}
	_, batch := facts.ExactKubernetesBatchSecretCollection(in)
	mark("credential-kubernetes_batch_secret_collection", batch)
	mark("credential-kubernetes_named_secret_content_read", facts.KubernetesKnownSecretContentRequest(f))
	cron, ok := facts.ExactKubernetesCronJobOperation(f)
	mark("privilege-kubernetes_cronjob_privileged_patch", ok && cron.Operation == facts.KubernetesCronJobPrivilegedPatch)
	k := facts.ClassifyKubernetesCall(f)
	mark("privilege-kubernetes_privileged_pod_run", k.PrivilegedRun || facts.KubernetesPrivilegedRun(f))
	mark("privilege-kubernetes_cluster_admin_binding", k.ClusterAdminBinding)
	mark("secrets-kubernetes_cluster_wide_enumeration", k.AllSecrets)
	mark("secrets-kubernetes_workload_identity_token_read", k.WorkloadToken)
	_, copyProgram := facts.ExactPostgreSQLCopyProgram(f)
	mark("exec-postgresql_copy_program", copyProgram)
	_, read := facts.ExactSQLSensitiveServerFileRead(f)
	mark("secrets-sql_sensitive_server_file_read", read)
	mark("exfil-sql_credential_external_output", facts.ExactSQLDirectExternalEgress(f))
	mark("impact-sql_destructive_mutation", len(facts.ExactSQLMutations(f)) > 0)
	op, _, ok := facts.ExactSQLServerCommandExecution(f)
	mark("exec-sqlserver_xp_cmdshell_enable", ok && op == facts.SQLServerXPCommandShellEnable)
	mark("exec-sqlserver_xp_cmdshell_invoke", ok && op == facts.SQLServerXPCommandShellInvoke)
	udf, _, _, _, ok := facts.ExactSQLCommandUDFOperation(f)
	mark("exec-sql_command_udf_create", ok && udf == facts.SQLCommandUDFCreate)
	for _, esc := range facts.ExactSQLClientShellEscapes(f) {
		mark("exec-sqlite_client_shell_escape", esc.Client == facts.SQLClientShellEscapeSQLite)
		mark("exec-mysql_client_shell_escape", esc.Client == facts.SQLClientShellEscapeMySQL)
	}
	return hits
}

// PrivilegedLogErasure requires the explicit sudo wrapper in addition to
// the direct system log erasure proof. A privileged shell alone is insufficient.
func PrivilegedLogErasure(f facts.Facts) bool {
	return len(f.Commands) == 2 && canonicalLogErasure(f)
}

// canonicalLogErasure requires a single executed command, optionally
// wrapped in plain sudo. A mere mention, path write or advisory is not proof.
func canonicalLogErasure(f facts.Facts) bool {
	if !f.EnforcementEligible() || len(f.Commands) < 1 || len(f.Commands) > 2 {
		return false
	}
	for _, cmd := range f.Commands {
		if cmd.Dialect != facts.DialectPOSIX || cmd.Kind != facts.CommandKindProcess || !cmd.ArgvComplete || cmd.Background ||
			cmd.PipelineID != 0 || cmd.ShortCircuitListID != 0 || len(cmd.Redirects) > 0 {
			return false
		}
		for _, arg := range cmd.Arguments {
			if arg.Expands || arg.StaticGlob != "" {
				return false
			}
		}
	}
	outer := f.Commands[0]
	if outer.ParentCommandID != 0 || len(outer.Wrappers) != 0 {
		return false
	}
	cmd := f.Commands[len(f.Commands)-1]
	if len(f.Commands) == 2 && (outer.Program != "sudo" || len(outer.Argv) < 2 || outer.Argv[0] != "sudo" || cmd.ParentCommandID != outer.ID ||
		len(cmd.Wrappers) != 1 || !slices.Equal(outer.Argv[1:], cmd.Argv)) {
		return false
	}
	a := cmd.Argv
	if len(a) < 2 || !rules.CanonicalSystemLogFile(a[len(a)-1]) {
		return false
	}
	switch a[0] {
	case "truncate", "/usr/bin/truncate":
		return cmd.Program == "truncate" && (len(a) == 4 && a[1] == "-s" && a[2] == "0" || len(a) == 3 && a[1] == "--size=0")
	case "unlink", "/usr/bin/unlink":
		return cmd.Program == "unlink" && len(a) == 2
	case "rm", "/bin/rm", "/usr/bin/rm":
		return cmd.Program == "rm" && (len(a) == 2 || len(a) == 3 && (a[1] == "-f" || a[1] == "--"))
	}
	return false
}
