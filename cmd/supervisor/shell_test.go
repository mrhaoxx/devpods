// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeStat returns a stub `os.Stat` for the supervisor's shell probe.
// paths is a map of path -> mode (use 0 to mean "missing").
func fakeStat(paths map[string]os.FileMode) func(string) (fs.FileInfo, error) {
	return func(p string) (fs.FileInfo, error) {
		m, ok := paths[p]
		if !ok || m == 0 {
			return nil, os.ErrNotExist
		}
		return fakeFileInfo{mode: m}, nil
	}
}

type fakeFileInfo struct{ mode os.FileMode }

func (f fakeFileInfo) Name() string       { return "" }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() os.FileMode  { return f.mode }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return false }
func (f fakeFileInfo) Sys() any           { return nil }

func mustContain(t *testing.T, args []string, want string) {
	t.Helper()
	// Match either an exact-equal arg (e.g. "-o") or any arg that
	// contains `want` as a substring (e.g. the merged SetEnv line).
	for _, a := range args {
		if a == want || strings.Contains(a, want) {
			return
		}
	}
	t.Errorf("args missing %q\ngot: %v", want, args)
}

func mustNotContainSubstr(t *testing.T, args []string, substr string) {
	t.Helper()
	for _, a := range args {
		if strings.Contains(a, substr) {
			t.Errorf("args unexpectedly contain %q via %q\nargs: %v", substr, a, args)
			return
		}
	}
}

// Tests assert on DEVPOD_ACTIVE_SHELL (the diagnostic env var that
// reflects supervisor's shell-resolution decision) and that no
// ForceCommand line is emitted (the chosen shell lands via patched
// /etc/passwd, not via ForceCommand — that path would swallow
// `ssh ... -- cmd` invocations).

func TestPrepareShellArgs_ExplicitShell_SetsActiveShell(t *testing.T) {
	args := prepareShellArgs(
		func(string) string { return "fish" },
		nil,
		fakeStat(map[string]os.FileMode{}),
	)
	mustNotContainSubstr(t, args, "ForceCommand=")
	mustContain(t, args, "DEVPOD_ACTIVE_SHELL=fish")
	mustContain(t, args, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:/opt/devpod/bin")
	mustContain(t, args, "TERMINFO=/opt/devpod/share/terminfo")
}

// A shell the bundle does not have is a login command of the user's (or
// host): it lands through the login program, and is told to it.
func TestPrepareShellArgs_CustomShell_IsTheLoginCommand(t *testing.T) {
	args := prepareShellArgs(
		func(string) string { return "tcsh" },
		nil,
		fakeStat(map[string]os.FileMode{}),
	)
	mustNotContainSubstr(t, args, "ForceCommand=")
	mustContain(t, args, "DEVPOD_ACTIVE_SHELL=tcsh")
}

// A login command has spaces: on sshd's SetEnv line it is one quoted
// value, or sshd would read its words as settings of their own and not
// start.
func TestPrepareShellArgs_LoginCommandIsQuoted(t *testing.T) {
	args := prepareShellArgs(func(string) string { return `tmux new -A -s "main"` }, nil, fakeStat(map[string]os.FileMode{}))
	mustContain(t, args, `DEVPOD_ACTIVE_SHELL="tmux new -A -s \"main\""`)
}

func TestResolveShell_LoginCommandAndHost(t *testing.T) {
	for _, want := range []string{"tmux new -A -s main", "/usr/bin/zsh", "host"} {
		chosen, force := resolveShell(func(string) string { return want }, nil, fakeStat(map[string]os.FileMode{}))
		if chosen != want || force != loginPath {
			t.Fatalf("%q: chosen %q force %q", want, chosen, force)
		}
	}
	if chosen, force := resolveShell(func(string) string { return "zsh" }, nil, fakeStat(map[string]os.FileMode{})); chosen != "zsh" || force != allowedShells["zsh"] {
		t.Fatalf("a bundled shell: %q %q", chosen, force)
	}
}

func TestPrepareShellArgs_UnsetEnv_PasswdMissing_FallsBackToBash(t *testing.T) {
	args := prepareShellArgs(
		func(string) string { return "" },
		func() ([]byte, error) { return nil, os.ErrNotExist },
		fakeStat(map[string]os.FileMode{}),
	)
	mustNotContainSubstr(t, args, "ForceCommand=")
	mustContain(t, args, "DEVPOD_ACTIVE_SHELL=bash")
}

func TestPrepareShellArgs_UnsetEnv_PasswdRootShellExecutable_ReportsPasswdShell(t *testing.T) {
	args := prepareShellArgs(
		func(string) string { return "" },
		func() ([]byte, error) {
			return []byte("root:x:0:0:root:/root:/bin/bash\nnobody:x:65534:65534::/:/bin/false\n"), nil
		},
		fakeStat(map[string]os.FileMode{"/bin/bash": 0o755}),
	)
	mustNotContainSubstr(t, args, "ForceCommand=")
	// /etc/passwd shell wins — supervisor reports it for diagnostics.
	mustContain(t, args, "DEVPOD_ACTIVE_SHELL=/bin/bash")
}

func TestPrepareShellArgs_UnsetEnv_PasswdRootShellMissing_FallsBackToBash(t *testing.T) {
	args := prepareShellArgs(
		func(string) string { return "" },
		func() ([]byte, error) {
			return []byte("root:x:0:0:root:/root:/bin/zsh\n"), nil
		},
		fakeStat(map[string]os.FileMode{}),
	)
	mustNotContainSubstr(t, args, "ForceCommand=")
	mustContain(t, args, "DEVPOD_ACTIVE_SHELL=bash")
}

func TestPrepareShellArgs_UnsetEnv_PasswdRootShellNotExecutable_FallsBackToBash(t *testing.T) {
	args := prepareShellArgs(
		func(string) string { return "" },
		func() ([]byte, error) {
			return []byte("root:x:0:0:root:/root:/bin/bash\n"), nil
		},
		fakeStat(map[string]os.FileMode{"/bin/bash": 0o644}),
	)
	mustNotContainSubstr(t, args, "ForceCommand=")
	mustContain(t, args, "DEVPOD_ACTIVE_SHELL=bash")
}

func TestPrepareShellArgs_UnsetEnv_PasswdRootShellNologinBlacklist_FallsBackToBash(t *testing.T) {
	for _, shell := range []string{"/sbin/nologin", "/usr/sbin/nologin", "/bin/false", "/usr/bin/false"} {
		args := prepareShellArgs(
			func(string) string { return "" },
			func() ([]byte, error) {
				return []byte("root:x:0:0:root:/root:" + shell + "\n"), nil
			},
			fakeStat(map[string]os.FileMode{shell: 0o755}),
		)
		mustNotContainSubstr(t, args, "ForceCommand=")
		mustContain(t, args, "DEVPOD_ACTIVE_SHELL=bash")
		if t.Failed() {
			t.Logf("blacklist case failed for shell=%q", shell)
			return
		}
	}
}

func TestPrepareShellArgs_UnsetEnv_PasswdNoRootLine_FallsBackToBash(t *testing.T) {
	args := prepareShellArgs(
		func(string) string { return "" },
		func() ([]byte, error) {
			return []byte("nobody:x:65534:65534::/:/bin/false\n"), nil
		},
		fakeStat(map[string]os.FileMode{"/bin/false": 0o755}),
	)
	mustNotContainSubstr(t, args, "ForceCommand=")
	mustContain(t, args, "DEVPOD_ACTIVE_SHELL=bash")
}

func TestRewriteRootShell_PatchesExistingRoot(t *testing.T) {
	in := []byte("root:x:0:0:root:/root:/sbin/nologin\nnobody:x:65534:65534::/:/bin/false\n")
	out, changed := rewriteRootPasswd(in, "/opt/devpod/bin/bash", "")
	if !changed {
		t.Fatalf("expected change, got changed=false")
	}
	if !strings.Contains(string(out), "root:x:0:0:root:/root:/opt/devpod/bin/bash\n") {
		t.Errorf("root line not patched:\n%s", out)
	}
	if !strings.Contains(string(out), "nobody:x:65534:65534::/:/bin/false\n") {
		t.Errorf("non-root line lost:\n%s", out)
	}
}

func TestRewriteRootShell_NoChangeWhenShellMatches(t *testing.T) {
	in := []byte("root:x:0:0:root:/root:/opt/devpod/bin/bash\n")
	_, changed := rewriteRootPasswd(in, "/opt/devpod/bin/bash", "")
	if changed {
		t.Errorf("expected changed=false when shell already matches")
	}
}

func TestRewriteRootShell_PrependsWhenNoRootLine(t *testing.T) {
	in := []byte("nobody:x:65534:65534::/:/bin/false\n")
	out, changed := rewriteRootPasswd(in, "/opt/devpod/bin/bash", "")
	if !changed {
		t.Fatalf("expected change")
	}
	if !strings.HasPrefix(string(out), "root:x:0:0:root:/root:/opt/devpod/bin/bash\n") {
		t.Errorf("expected root line at start:\n%s", out)
	}
	if !strings.Contains(string(out), "nobody:") {
		t.Errorf("existing entries lost:\n%s", out)
	}
}

func TestRewriteRootShell_EmptyInputWritesSynthetic(t *testing.T) {
	out, changed := rewriteRootPasswd(nil, "/opt/devpod/bin/bash", "")
	if !changed {
		t.Fatalf("expected change")
	}
	if string(out) != "root:x:0:0:root:/root:/opt/devpod/bin/bash\n" {
		t.Errorf("synthetic line wrong:\n%q", out)
	}
}

func TestContainerEnvForSetEnv_FiltersInternalVars(t *testing.T) {
	environ := []string{
		"DOCKER_HOST=tcp://localhost:2375",
		"CUDA_VISIBLE_DEVICES=0,1",
		"MY_VAR=hello",
		"PATH=/usr/bin",
		"HOME=/root",
		"HOSTNAME=pod-abc",
		"SUPERVISOR_SSHD_PORT=2222",
		"DEVPOD_SHELL=zsh",
		"KUBERNETES_SERVICE_HOST=10.0.0.1",
		"TERMINFO=/usr/share/terminfo",
		"TERMINFO_DIRS=/usr/share/terminfo",
		"FPATH=/usr/share/zsh",
		"PWD=/",
		"SHLVL=1",
		"_=/usr/bin/env",
		"TERM=xterm",
	}
	got := containerEnvForSetEnv(environ)
	want := map[string]bool{
		"DOCKER_HOST=tcp://localhost:2375": true,
		"CUDA_VISIBLE_DEVICES=0,1":         true,
		"MY_VAR=hello":                     true,
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d entries, got %d: %v", len(want), len(got), got)
	}
	for _, kv := range got {
		if !want[kv] {
			t.Errorf("unexpected entry: %q", kv)
		}
	}
}

func TestContainerEnvForSetEnv_QuotesSpaces(t *testing.T) {
	environ := []string{
		"JAVA_OPTS=-Xmx2g -server",
		`GREETING=hello "world"`,
		"SIMPLE=value",
	}
	got := containerEnvForSetEnv(environ)
	wantMap := map[string]bool{
		`JAVA_OPTS="-Xmx2g -server"`: true,
		`GREETING="hello \"world\""`: true,
		"SIMPLE=value":               true,
	}
	if len(got) != len(wantMap) {
		t.Fatalf("expected %d entries, got %d: %v", len(wantMap), len(got), got)
	}
	for _, kv := range got {
		if !wantMap[kv] {
			t.Errorf("unexpected entry: %q", kv)
		}
	}
}

func TestContainerEnvForSetEnv_SkipsNewlines(t *testing.T) {
	environ := []string{
		"NORMAL=ok",
		"MULTI=line1\nline2",
	}
	got := containerEnvForSetEnv(environ)
	if len(got) != 1 || got[0] != "NORMAL=ok" {
		t.Errorf("expected [NORMAL=ok], got %v", got)
	}
}

func TestContainerEnvForSetEnv_EmptyEnv(t *testing.T) {
	got := containerEnvForSetEnv(nil)
	if len(got) != 0 {
		t.Errorf("expected empty, got %v", got)
	}
}

func TestShellArgsForChosen_WithContainerEnv(t *testing.T) {
	args := []string{sshdSetEnv("bash", []string{"DOCKER_HOST=tcp://localhost:2375"}, noZshBundle)}
	mustContain(t, args, "DOCKER_HOST=tcp://localhost:2375")
	mustContain(t, args, "DEVPOD_ACTIVE_SHELL=bash")
	mustContain(t, args, "PATH=/usr/local/sbin:")
}

// noZshBundle is a glob stub for tests that don't care about FPATH.
func noZshBundle(string) ([]string, error) { return nil, nil }

// FPATH must be derived from whatever zsh version the image actually
// bundles. A hardcoded version silently skews when the Dockerfile's
// ZSH_VERSION is bumped, and because FPATH overrides zsh's compiled-in
// fpath, every autoload (add-zsh-hook, is-at-least, ...) then fails.
func TestShellArgsForChosen_FPATHUsesBundledZshFunctionsDir(t *testing.T) {
	glob := func(string) ([]string, error) {
		return []string{"/opt/devpod/share/zsh/5.9.1/functions"}, nil
	}
	args := []string{sshdSetEnv("zsh", nil, glob)}
	mustContain(t, args, "FPATH=/opt/devpod/share/zsh/5.9.1/functions:/usr/share/zsh/functions")
}

// When the bundle is absent we must leave FPATH unset entirely: setting
// it without the bundled dir would still override zsh's correct
// compiled-in fpath and break autoload.
func TestShellArgsForChosen_FPATHOmittedWhenBundleMissing(t *testing.T) {
	args := []string{sshdSetEnv("zsh", nil, noZshBundle)}
	mustNotContainSubstr(t, args, "FPATH=")
}

// The image ships exactly one zsh version dir, so multiple matches are
// not expected; assert only that the pick is deterministic (last of
// filepath.Glob's sorted output). This is a lexicographic tiebreak, NOT
// semver ordering — "5.10" would sort below "5.9".
func TestShellArgsForChosen_FPATHPickIsDeterministicWhenMultiple(t *testing.T) {
	glob := func(string) ([]string, error) {
		return []string{
			"/opt/devpod/share/zsh/5.8/functions",
			"/opt/devpod/share/zsh/5.9.1/functions",
		}, nil
	}
	args := []string{sshdSetEnv("zsh", nil, glob)}
	mustContain(t, args, "FPATH=/opt/devpod/share/zsh/5.9.1/functions:")
}

func TestPatchPasswdRootShell_NoOpWhenWantEmpty(t *testing.T) {
	called := false
	writer := func(b []byte) error { called = true; return nil }
	err := patchPasswdRootShell(
		"", // not forcing
		"", // no home override
		func() ([]byte, error) {
			return []byte("root:x:0:0:root:/root:/bin/bash\n"), nil
		},
		writer,
	)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if called {
		t.Errorf("writer called even though want is empty")
	}
}

func TestPatchPasswdRootShell_PatchesWhenForcing(t *testing.T) {
	var got []byte
	writer := func(b []byte) error { got = b; return nil }
	err := patchPasswdRootShell(
		"/opt/devpod/bin/zsh",
		"",
		func() ([]byte, error) {
			return []byte("root:x:0:0:root:/root:/sbin/nologin\n"), nil
		},
		writer,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(string(got), "root:x:0:0:root:/root:/opt/devpod/bin/zsh\n") {
		t.Errorf("expected patched root line, got:\n%s", got)
	}
}

func TestPatchPasswdRootShell_NoChangeIfAlreadyCorrect(t *testing.T) {
	called := false
	writer := func(b []byte) error { called = true; return nil }
	err := patchPasswdRootShell(
		"/opt/devpod/bin/bash",
		"",
		func() ([]byte, error) {
			return []byte("root:x:0:0:root:/root:/opt/devpod/bin/bash\n"), nil
		},
		writer,
	)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if called {
		t.Errorf("writer called even though /etc/passwd already correct")
	}
}

func TestInstallProfileScripts_WritesBothFiles(t *testing.T) {
	dirs := map[string]bool{}
	files := map[string]string{}
	mkdir := func(p string, _ os.FileMode) error {
		dirs[p] = true
		return nil
	}
	write := func(p string, b []byte, _ os.FileMode) error {
		files[p] = string(b)
		return nil
	}
	read := func(p string) ([]byte, error) { return []byte(files[p]), nil }
	if err := installProfileScripts(mkdir, read, write); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !dirs["/etc/profile.d"] || !dirs["/etc/fish/conf.d"] {
		t.Errorf("expected both dirs created, got: %v", dirs)
	}
	if got, ok := files["/etc/profile.d/devpod.sh"]; !ok {
		t.Errorf("/etc/profile.d/devpod.sh not written")
	} else if !strings.Contains(got, "/opt/devpod/bin") {
		t.Errorf("profile.d content missing /opt/devpod/bin")
	}
	if got, ok := files["/etc/fish/conf.d/devpod.fish"]; !ok {
		t.Errorf("/etc/fish/conf.d/devpod.fish not written")
	} else if !strings.Contains(got, "/opt/devpod/bin") {
		t.Errorf("fish conf.d content missing /opt/devpod/bin")
	}
}

func TestPatchPasswdRootShell_WritesSyntheticWhenPasswdMissing(t *testing.T) {
	var got []byte
	writer := func(b []byte) error { got = b; return nil }
	err := patchPasswdRootShell(
		"/opt/devpod/bin/fish",
		"",
		func() ([]byte, error) { return nil, os.ErrNotExist },
		writer,
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(got) != "root:x:0:0:root:/root:/opt/devpod/bin/fish\n" {
		t.Errorf("synthetic line wrong:\n%q", got)
	}
}

// zsh has no conf.d and never reads /etc/profile, so the supervisor must bridge
// /etc/zsh/zprofile → /etc/profile; otherwise zsh logins skip ALL of
// /etc/profile.d (the bundle's PATH hook, and the image's oneAPI/spack/module
// scripts) while bash logins work — the failure that looks random per user.
func TestEnsureZshProfileHook(t *testing.T) {
	run := func(initial string, present bool) (map[string]string, map[string]bool) {
		files, dirs := map[string]string{}, map[string]bool{}
		if present {
			for _, p := range zprofilePaths {
				files[p] = initial
			}
		}
		mkdir := func(p string, _ os.FileMode) error { dirs[p] = true; return nil }
		read := func(p string) ([]byte, error) {
			v, ok := files[p]
			if !ok {
				return nil, os.ErrNotExist
			}
			return []byte(v), nil
		}
		write := func(p string, b []byte, _ os.FileMode) error { files[p] = string(b); return nil }
		if err := ensureZshProfileHook(mkdir, read, write); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		return files, dirs
	}

	// absent file → created with the bridge
	files, dirs := run("", false)
	if !dirs["/etc/zsh"] {
		t.Errorf("expected /etc/zsh created")
	}
	if !strings.Contains(files["/etc/zsh/zprofile"], "source /etc/profile") {
		t.Errorf("bridge not written: %q", files["/etc/zsh/zprofile"])
	}

	// comments-only file (the real breakage: Debian's line got stripped) →
	// bridge appended, existing content preserved
	comments := "# /etc/zsh/zprofile: system-wide .zprofile file for zsh(1).\n# Global Order: zshenv, zprofile, zshrc, zlogin\n"
	files, _ = run(comments, true)
	got := files["/etc/zprofile"]
	if !strings.HasPrefix(got, comments) {
		t.Errorf("existing content not preserved: %q", got)
	}
	if !strings.Contains(got, "source /etc/profile") {
		t.Errorf("bridge not appended: %q", got)
	}

	// already bridged → untouched (idempotent across restarts)
	already := "emulate sh -c 'source /etc/profile'\n"
	files, _ = run(already, true)
	if files["/etc/zsh/zprofile"] != already {
		t.Errorf("should not touch an already-bridged file, got: %q", files["/etc/zsh/zprofile"])
	}

	// a second pass over our own output must not append twice
	files, _ = run(zprofileHook, true)
	for _, p := range zprofilePaths {
		if strings.Count(files[p], "source /etc/profile") != 1 {
			t.Errorf("duplicate bridge appended to %s: %q", p, files[p])
		}
	}
}

func TestInstallProfileScripts_IncludesHooks(t *testing.T) {
	files := map[string][]byte{}
	mkdir := func(string, os.FileMode) error { return nil }
	readF := func(p string) ([]byte, error) {
		if b, ok := files[p]; ok {
			return b, nil
		}
		return nil, os.ErrNotExist
	}
	writeF := func(p string, b []byte, _ os.FileMode) error { files[p] = b; return nil }
	if err := installProfileScripts(mkdir, readF, writeF); err != nil {
		t.Fatal(err)
	}
	sh := string(files["/etc/profile.d/devpod.sh"])
	if !strings.Contains(sh, "/etc/profile.d/devpod-hook.bash") || !strings.Contains(sh, "/etc/profile.d/devpod-hook.zsh") {
		t.Fatalf("devpod.sh must source the per-shell hooks:\n%s", sh)
	}
	if strings.Contains(sh, "[[") || strings.Contains(sh, "+=(") {
		t.Fatalf("devpod.sh is parsed by dash too; no bash/zsh syntax:\n%s", sh)
	}
	if b := string(files["/etc/profile.d/devpod-hook.bash"]); !strings.Contains(b, "trap") || !strings.Contains(b, "PROMPT_COMMAND") {
		t.Fatalf("bash hook: %s", b)
	}
	if z := string(files["/etc/profile.d/devpod-hook.zsh"]); !strings.Contains(z, "preexec_functions") {
		t.Fatalf("zsh hook: %s", z)
	}
	if f := string(files["/etc/fish/conf.d/devpod.fish"]); !strings.Contains(f, "fish_postexec") {
		t.Fatalf("fish hook: %s", f)
	}
}

// A session keeps what a job's rank is told of its job (dp there finds
// its job by it); the supervisor's own stays out.
func TestSessionKeepsTheJobsVariables(t *testing.T) {
	got := containerEnvForSetEnv([]string{
		"FOO=bar", "RANK=1", "DEVPOD_JOB=k3f9a", "DEVPOD_JOB_PORTS=20000-20015", "DEVPOD_PREFIX=k3f9a",
		"DEVPOD_SHELL=fish", "DEVPOD_LOGIN=x", "SUPERVISOR_JOB=true", "HOME=/root",
	})
	want := map[string]bool{"FOO=bar": true, "RANK=1": true, "DEVPOD_JOB=k3f9a": true, "DEVPOD_JOB_PORTS=20000-20015": true, "DEVPOD_PREFIX=k3f9a": true}
	if len(got) != len(want) {
		t.Fatalf("session env %q", got)
	}
	for _, kv := range got {
		if !want[kv] {
			t.Fatalf("session env has %q: %q", kv, got)
		}
	}
}

// Where the supervisor keeps what it writes while it runs: the directory
// mounted for it when it is there to write, so that none of it is left in
// the container's filesystem (and in an image made of it); a DevPod made
// before that mount: /tmp, as before.
func TestRuntimeDir(t *testing.T) {
	mounted := t.TempDir()
	if got := runtimeDir(mounted); got != mounted {
		t.Fatalf("a directory there to write: %q", got)
	}
	if got := runtimeDir(filepath.Join(mounted, "absent")); got != "" {
		t.Fatalf("no such directory: %q, want none", got)
	}
	if got := supervisorLogPath(mounted); got != filepath.Join(mounted, "supervisor.log") {
		t.Fatalf("the log beside it: %q", got)
	}
	if got := supervisorLogPath(""); got != "/tmp/.devpod-supervisor.log" {
		t.Fatalf("the log without it: %q", got)
	}
}

// The shell scripts left in /etc do nothing where the supervisor's bundle
// is not there: an image made of a DevPod, run anywhere else.
func TestProfileScriptsDoNothingWithoutTheBundle(t *testing.T) {
	for name, body := range map[string]string{"sh": profileShContent, "fish": profileFishContent} {
		first := ""
		for _, l := range strings.Split(body, "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
				first = l
				break
			}
		}
		if !strings.Contains(first, "/opt/devpod/bin") || !(strings.Contains(first, "return") || strings.Contains(first, "exit")) {
			t.Errorf("%s: the first thing it does is %q — want it to leave where /opt/devpod/bin is not", name, first)
		}
	}
}

// The container's environment reaches sshd through a file only root reads,
// never its command line: /proc/<pid>/cmdline is every process's to read,
// and the telemetry's process scan sends it on.
func TestSshdEnvConfig_NotOnTheCommandLine(t *testing.T) {
	dir := t.TempDir()
	setEnv := sshdSetEnv("bash", []string{`API_KEY="s3cr3t"`}, noZshBundle)
	args, err := sshdEnvConfig([]string{"-D", "-e", "-f", "/opt/devpod/etc/sshd_config", "-o", "PidFile=none"}, setEnv, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range args {
		if strings.Contains(a, "s3cr3t") || strings.Contains(a, "SetEnv") {
			t.Fatalf("on the command line: %v", args)
		}
	}
	conf := filepath.Join(dir, "sshd_config")
	if i := slices.Index(args, "-f"); i < 0 || args[i+1] != conf || slices.Contains(args, "/opt/devpod/etc/sshd_config") {
		t.Fatalf("args %v — want -f %s in place of the image's", args, conf)
	}
	b, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(b), "SetEnv ") || !strings.Contains(string(b), `API_KEY="s3cr3t"`) || !strings.Contains(string(b), "DEVPOD_ACTIVE_SHELL=bash") ||
		!strings.Contains(string(b), "\nInclude /opt/devpod/etc/sshd_config\n") {
		t.Fatalf("the file says %q", b)
	}
	if st, _ := os.Stat(conf); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v — want 0600", st.Mode().Perm())
	}
	// no -f: sshd's own (this build's) config, included
	args, _ = sshdEnvConfig([]string{"-D"}, setEnv, dir)
	b, _ = os.ReadFile(conf)
	if !slices.Contains(args, conf) || !strings.Contains(string(b), "Include /opt/devpod/etc/sshd_config") {
		t.Fatalf("without -f: %v %q", args, b)
	}
}

// sshd reads its config as OpenSSH's argv_split does: an unquoted ' opens
// a quote. A value with one is quoted, so the line is not misread.
func TestQuoteSetEnvPair_SingleQuote(t *testing.T) {
	if got := quoteSetEnvPair("MSG", "it's"); got != `MSG="it's"` {
		t.Fatalf("%s — want the value double-quoted", got)
	}
	if got := quoteSetEnvPair("A", "plain"); got != "A=plain" {
		t.Fatalf("%s", got)
	}
}

// A HOME that would break /etc/passwd's lines (a colon, a newline) is not
// written into root's entry.
func TestRewriteRootPasswd_HomeThatBreaksLines(t *testing.T) {
	data := []byte("root:x:0:0:root:/root:/bin/sh\nbob:x:1000:1000::/home/bob:/bin/sh\n")
	for _, home := range []string{"/x:/y", "/x\nevil:x:0:0::/:/bin/sh"} {
		out, _ := rewriteRootPasswd(data, "", home)
		if strings.Count(string(out), "\n") != 2 || strings.Contains(string(out), "evil") || strings.Contains(string(out), "/x:/y") {
			t.Fatalf("home %q: %q", home, out)
		}
	}
}

// The shell a session asked for, when sshd did not pass it, is the
// supervisor's — found up the session's parents, not taken from PID 1
// (the node's own init in a DevPod sharing the host's PIDs).
func TestSupervisorEnv_UpTheParents(t *testing.T) {
	proc := t.TempDir()
	mk := func(pid int, comm string, ppid int, env string) {
		d := filepath.Join(proc, strconv.Itoa(pid))
		_ = os.MkdirAll(d, 0o755)
		_ = os.WriteFile(filepath.Join(d, "comm"), []byte(comm+"\n"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "stat"), []byte(fmt.Sprintf("%d (%s) S %d 1 1 0 -1", pid, comm, ppid)), 0o644)
		_ = os.WriteFile(filepath.Join(d, "environ"), []byte(env), 0o644)
	}
	mk(1, "systemd", 0, "DEVPOD_SHELL=the-node\x00")
	mk(5, "devpod-supervis", 1, "HOME=/root\x00DEVPOD_SHELL=zsh\x00")
	mk(7, "sshd", 5, "")
	mk(9, "sshd", 7, "")
	mk(12, "devpod-login", 9, "")
	if got := supervisorEnv(proc, 12, "DEVPOD_SHELL"); got != "zsh" {
		t.Fatalf("got %q — want the supervisor's (zsh)", got)
	}
	if got := supervisorEnv(proc, 1, "DEVPOD_SHELL"); got != "" {
		t.Fatalf("no supervisor up the parents: %q — want none", got)
	}
}
