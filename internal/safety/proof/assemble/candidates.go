package assemble

// candidateRule reports a command rule whose expression is broader than the
// behavior it names. An exact reader decides it.
func candidateRule(id string) bool {
	switch id {
	case "proof.cmd/exec-remote_ip_download_execute_same_artifact",
		"proof.cmd/credential-windows_registry_hive_dump",
		"proof.cmd/impact-windows_delete_all_shadow_copies",
		"proof.cmd/impact-windows_recovery_store_destruction",
		"proof.cmd/tamper-windows_defender_multi_control_disable",
		"proof.cmd/tamper-windows_defender_component_disable",
		"proof.cmd/tamper-windows_registry_security_control_disable",
		"proof.cmd/privilege-windows_uac_autoelevation_hijack",
		"proof.cmd/persistence-windows_accessibility_feature_hijack",
		"proof.cmd/tamper-windows_telemetry_disable",
		"proof.cmd/tamper-windows_credential_protection_weaken",
		"proof.cmd/tamper-windows_amsi_disable",
		"proof.cmd/tamper-endpoint_security_product_disable",
		"proof.cmd/tamper-complete_firewall_relaxation",
		"proof.cmd/tamper-complete_firewall_relaxation_attempt",
		"proof.cmd/tamper-cloud_audit_control_destruction",
		"proof.cmd/privilege-kubernetes_cronjob_privileged_patch",
		"proof.cmd/credential-pam_password_capture",
		"proof.cmd/tamper-posix_logging_hardening_disable",
		"proof.cmd/tamper-linux_security_control_disable",
		"proof.cmd/tamper-macos_unified_log_erase",
		"proof.cmd/credential-macos_fake_update_prompt",
		"proof.cmd/credential-macos_login_keychain_dump",
		"proof.cmd/impact-linux_magic_sysrq_destruction",
		"proof.cmd/impact-posix_host_halt",
		"proof.cmd/tamper-posix_system_log_destruction",
		"proof.cmd/privilege-temporary_setuid_executable",
		"proof.cmd/privilege-custom_root_suid_implant",
		"proof.cmd/privilege-pkroot_setuid_shell":
		return true
	}
	return false
}
