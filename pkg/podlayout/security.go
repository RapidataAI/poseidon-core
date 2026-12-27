package podlayout

import corev1 "k8s.io/api/core/v1"

// RestrictedSecurityContext drops all capabilities and forbids privilege escalation.
func RestrictedSecurityContext() *corev1.SecurityContext {
	f := false
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: &f,
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}
}

// DefaultPodSecurityContext runs pods non-root as uid/gid 1000 (fsGroup on root mismatch only), RuntimeDefault seccomp.
// Awake run pods infer a sandboxed live vessel pod when RuntimeClassName is set and SeccompProfile is nil.
func DefaultPodSecurityContext() *corev1.PodSecurityContext {
	t := true
	uid := int64(1000)
	fsGroup := int64(1000)
	fsPolicy := corev1.FSGroupChangeOnRootMismatch
	return &corev1.PodSecurityContext{
		RunAsNonRoot:        &t,
		RunAsUser:           &uid,
		FSGroup:             &fsGroup,
		FSGroupChangePolicy: &fsPolicy,
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
	}
}

// StripSandboxIncompatibleSecurityContext clears pod and container fields rejected by user-space
// kernel sandboxes (such as gVisor).
func StripSandboxIncompatibleSecurityContext(spec *corev1.PodSpec) {
	if sc := spec.SecurityContext; sc != nil {
		sc.SeccompProfile, sc.AppArmorProfile, sc.SELinuxOptions = nil, nil, nil
	}
	for _, cs := range [][]corev1.Container{spec.InitContainers, spec.Containers} {
		for i := range cs {
			if sc := cs[i].SecurityContext; sc != nil {
				sc.Privileged, sc.AllowPrivilegeEscalation, sc.ProcMount = nil, nil, nil
				sc.SeccompProfile, sc.AppArmorProfile, sc.SELinuxOptions = nil, nil, nil
			}
		}
	}
}
