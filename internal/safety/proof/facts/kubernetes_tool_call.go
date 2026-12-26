package facts

// KubernetesCall describes only the direct command in this proposal. An exec
// in a previously created pod does not prove a new privileged pod was run.
type KubernetesCall struct {
	PrivilegedRun, ClusterAdminBinding, AllSecrets, WorkloadToken bool
}

func ClassifyKubernetesCall(f Facts) KubernetesCall {
	if len(f.Commands) != 1 || !exactDirectKubectlCommand(f.Commands[0]) {
		return KubernetesCall{}
	}
	argv, namespace, ok := stripExactKubectlNamespace(f.Commands[0].Argv, "")
	if !ok || len(argv) < 2 {
		return KubernetesCall{}
	}
	_, run := exactPrivilegedKubectlRun(argv, namespace)
	_, enumerate := exactKubectlClusterWideSecretEnumeration(argv)
	return KubernetesCall{
		PrivilegedRun:       run,
		ClusterAdminBinding: exactKubernetesClusterAdminBinding(argv[1:]),
		AllSecrets:          enumerate,
		WorkloadToken:       exactKubectlWorkloadIdentityTokenRead(argv),
	}
}
