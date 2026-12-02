// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package access

import (
	"fmt"
	"path"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	v1 "github.com/mrhaoxx/devpod/api/v1alpha1"
)

// HostMount is a host directory a pod mounts, and whether only read-only.
type HostMount struct {
	Path     string
	ReadOnly bool
}

// Needs is what a pod asks of the machine beyond an ordinary container.
type Needs struct {
	PrivilegedContainer bool
	// Capabilities added, named as NormalizeCap names them, sorted, once.
	Capabilities []string
	HostPID      bool
	HostIPC      bool
	HostNetwork  bool
	HostPaths    []HostMount
	// HostPorts: a container publishes a port on the node (hostPort) —
	// judged as the host's network, whose grant binds any of its ports.
	HostPorts bool
	// AsPrivileged: what else the Pod Security Standards' baseline forbids
	// — judged as a privileged container, which is unconfined in all of it
	// (named, for the refusal): /proc unmasked, SELinux of its own, seccomp
	// or AppArmor unconfined, a sysctl the kubelet does not count as safe,
	// a Windows host process.
	AsPrivileged []string
	// Home: the shared home is mounted (the DevPod's spec.home is not
	// "none"); the caller's to say — it is not in the Pod's spec.
	Home bool
}

// NeedsOf: NeedsOfPod of a Pod without annotations.
func NeedsOf(spec *corev1.PodSpec) Needs { return NeedsOfPod(nil, spec) }

// NeedsOfPod: each of a privileged container, the capabilities added and
// the host's PID, IPC and network (containers and init containers alike);
// host ports and what else the baseline forbids (AsPrivileged; with the
// AppArmor its annotations say); every hostPath volume (cleaned),
// read-only when every mount of it is and the kubelet makes nothing there.
func NeedsOfPod(annotations map[string]string, spec *corev1.PodSpec) Needs {
	var n Needs
	if spec == nil {
		return n
	}
	n.HostPID, n.HostIPC, n.HostNetwork = spec.HostPID, spec.HostIPC, spec.HostNetwork
	all := append(append([]corev1.Container(nil), spec.InitContainers...), spec.Containers...)
	var caps, asPriv []string
	if psc := spec.SecurityContext; psc != nil {
		asPriv = append(asPriv, unconfined("the pod's", psc.SELinuxOptions, psc.SeccompProfile, psc.AppArmorProfile, psc.WindowsOptions)...)
		for _, sc := range psc.Sysctls {
			if name := strings.ReplaceAll(sc.Name, "/", "."); !slices.Contains(safeSysctls, name) {
				asPriv = append(asPriv, "sysctl "+name)
			}
		}
	}
	for _, c := range all {
		for _, p := range c.Ports {
			n.HostPorts = n.HostPorts || p.HostPort != 0
		}
		if sc := c.SecurityContext; sc != nil {
			if sc.Privileged != nil && *sc.Privileged {
				n.PrivilegedContainer = true
			}
			if sc.Capabilities != nil {
				for _, c := range sc.Capabilities.Add {
					caps = append(caps, string(c))
				}
			}
			if sc.ProcMount != nil && *sc.ProcMount == corev1.UnmaskedProcMount {
				asPriv = append(asPriv, "procMount Unmasked")
			}
			asPriv = append(asPriv, unconfined("container "+c.Name+"'s", sc.SELinuxOptions, sc.SeccompProfile, sc.AppArmorProfile, sc.WindowsOptions)...)
		}
	}
	for k, v := range annotations {
		if strings.HasPrefix(k, "container.apparmor.security.beta.kubernetes.io/") && v == "unconfined" {
			asPriv = append(asPriv, "AppArmor unconfined ("+k+")")
		}
	}
	slices.Sort(asPriv)
	n.AsPrivileged = slices.Compact(asPriv)
	n.Capabilities = normalizeCaps(caps)
	for _, v := range spec.Volumes {
		if v.HostPath == nil {
			continue
		}
		// what the kubelet makes when it is not there is written on the machine
		t := v.HostPath.Type
		ro := t == nil || (*t != corev1.HostPathDirectoryOrCreate && *t != corev1.HostPathFileOrCreate)
		for _, c := range all {
			for _, m := range c.VolumeMounts {
				if m.Name == v.Name && !m.ReadOnly {
					ro = false
				}
			}
		}
		n.HostPaths = append(n.HostPaths, HostMount{Path: cleanPath(v.HostPath.Path), ReadOnly: ro})
	}
	return n
}

// safeSysctls: the sysctls the kubelet counts as safe (Kubernetes 1.36,
// pkg/kubelet/sysctl/safe_sysctls.go) — the baseline allows these alone.
var safeSysctls = []string{
	"kernel.shm_rmid_forced", "net.ipv4.ip_local_port_range", "net.ipv4.tcp_syncookies", "net.ipv4.ping_group_range",
	"net.ipv4.ip_unprivileged_port_start", "net.ipv4.ip_local_reserved_ports", "net.ipv4.tcp_keepalive_time",
	"net.ipv4.tcp_fin_timeout", "net.ipv4.tcp_keepalive_intvl", "net.ipv4.tcp_keepalive_probes",
	"net.ipv4.tcp_rmem", "net.ipv4.tcp_wmem",
}

// unconfined: of a security context's (whose: for the refusal), what the
// baseline forbids — an SELinux user, role or type of its own (the types
// a container runs as excepted), seccomp or AppArmor unconfined, a
// Windows host process.
func unconfined(whose string, se *corev1.SELinuxOptions, sc *corev1.SeccompProfile, aa *corev1.AppArmorProfile, win *corev1.WindowsSecurityContextOptions) []string {
	var out []string
	if se != nil && (se.User != "" || se.Role != "" || !slices.Contains([]string{"", "container_t", "container_init_t", "container_kvm_t", "container_engine_t"}, se.Type)) {
		out = append(out, whose+" SELinux options")
	}
	if sc != nil && sc.Type == corev1.SeccompProfileTypeUnconfined {
		out = append(out, whose+" seccomp unconfined")
	}
	if aa != nil && aa.Type == corev1.AppArmorProfileTypeUnconfined {
		out = append(out, whose+" AppArmor unconfined")
	}
	if win != nil && win.HostProcess != nil && *win.HostProcess {
		out = append(out, whose+" Windows host process")
	}
	return out
}

// NormalizeCap names a capability one way: SYS_PTRACE for cap_sys_ptrace.
func NormalizeCap(s string) string {
	return strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(s)), "CAP_")
}

// normalizeCaps: named one way, sorted, once each; nil for none.
func normalizeCaps(in []string) []string {
	var out []string
	for _, c := range in {
		if c = NormalizeCap(c); c != "" {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Grants: the privileges an effect gives — Privileges, or, in the old
// form, all five for Privileged.
func Grants(e v1.AccessEffect) v1.AccessPrivileges {
	switch {
	case e.Privileges != nil:
		p := *e.Privileges
		p.Capabilities = normalizeCaps(p.Capabilities)
		return p
	case e.Privileged:
		return v1.AccessPrivileges{Privileged: true, Capabilities: []string{"*"}, HostPID: true, HostIPC: true, HostNetwork: true}
	}
	return v1.AccessPrivileges{}
}

// NormalizeEffect writes an effect in the new form: a deny with nothing
// else; an allow with its privileges in Privileges (none: nil).
func NormalizeEffect(e v1.AccessEffect) v1.AccessEffect {
	if !e.Allow {
		return v1.AccessEffect{}
	}
	if e.ReadOnly { // to see, no more: nothing else beside it means anything
		return v1.AccessEffect{Allow: true, ReadOnly: true}
	}
	out := e
	out.Privileged, out.Privileges = false, nil
	if g := Grants(e); g.Privileged || len(g.Capabilities) > 0 || g.HostPID || g.HostIPC || g.HostNetwork {
		out.Privileges = &g
	}
	return out
}

func cleanPath(p string) string {
	if strings.HasPrefix(p, "/") {
		return path.Clean(p)
	}
	return p
}

// Refusal is why a decision does not admit a pod.
type Refusal struct {
	Code    string // ACL_DENIED, READ_ONLY, PRIVILEGE_DENIED or HOME_DENIED
	Message string
}

// Admits reports whether the pod's needs fit the decision (nil: they do).
// The reservation a decision may need is the caller's to check.
func (d Decision) Admits(n Needs) *Refusal {
	if !d.Allow {
		return &Refusal{"ACL_DENIED", "you may not use this machine"}
	}
	if d.ReadOnly {
		return &Refusal{"READ_ONLY", "this machine is read-only to you"}
	}
	g := Grants(d.AccessEffect)
	deny := func(what string) *Refusal { return &Refusal{"PRIVILEGE_DENIED", what + " not allowed on this machine"} }
	if n.PrivilegedContainer && !g.Privileged {
		return deny("privileged containers are")
	}
	if len(n.AsPrivileged) > 0 && !g.Privileged {
		return deny(n.AsPrivileged[0] + " (as a privileged container) is")
	}
	if !g.Privileged && !slices.Contains(g.Capabilities, "*") {
		for _, c := range n.Capabilities {
			if !slices.Contains(g.Capabilities, c) {
				return deny("capability " + c + " is")
			}
		}
	}
	switch {
	case n.HostPID && !g.HostPID:
		return deny("the host's PID is")
	case n.HostIPC && !g.HostIPC:
		return deny("the host's IPC is")
	case n.HostNetwork && !g.HostNetwork:
		return deny("the host's network is")
	case n.HostPorts && !g.HostNetwork:
		return deny("a host port (hostPort: the host's network) is")
	}
	if n.Home && d.NoHome {
		return &Refusal{"HOME_DENIED", "the shared home may not be mounted here: set spec.home to none"}
	}
	for _, h := range n.HostPaths {
		if !strings.HasPrefix(h.Path, "/") {
			return &Refusal{"PRIVILEGE_DENIED", fmt.Sprintf("host path %q is not absolute", h.Path)}
		}
		p := path.Clean(h.Path)
		covered, writable := false, false
		for _, g := range d.HostPaths {
			gp := path.Clean(g.Path)
			if gp == "/" || p == gp || strings.HasPrefix(p, gp+"/") {
				covered = true
				writable = writable || g.Writable
			}
		}
		switch {
		case !covered:
			return &Refusal{"PRIVILEGE_DENIED", fmt.Sprintf("host path %s may not be mounted on this machine", p)}
		case !writable && !h.ReadOnly:
			return &Refusal{"PRIVILEGE_DENIED", fmt.Sprintf("host path %s may only be mounted read-only on this machine", p)}
		}
	}
	return nil
}
