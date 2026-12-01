// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package dpclient

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/mrhaoxx/devpod/internal/telemetry/config"
)

// dp is the console's CLI from inside a DevPod (design 2026-11-26): `dp
// job submit …`, `dp reserve …`, and sbatch, squeue and scancel by those
// names. It needs no key: it says it is this DevPod (its UID and its dp
// credential, both the controller's, under /etc/devpod) and the console
// runs the command for the DevPod's owner. The call goes where the
// DevPod's telemetry goes — its cluster's agent, or the console.

// dpTokenPath: the DevPod's dp credential (render.SecretKeyDPToken).
const dpTokenPath = "/etc/devpod/dp-token"

// Names: what dp is also called (the supervisor links each to itself).
var Names = []string{"dp", "srun", "sbatch", "squeue", "scancel", "sinfo"}

// sbatchValueFlags: sbatch's flags that take the next word as their value
// (so it is not the script).
var sbatchValueFlags = map[string]bool{"-N": true, "-n": true, "-t": true, "-J": true, "-o": true, "-e": true, "-p": true, "-c": true, "-G": true,
	"--nodes": true, "--ntasks": true, "--gpus": true, "--gpus-per-node": true, "--cpus-per-task": true, "--time": true, "--job-name": true,
	"--output": true, "--error": true, "--partition": true, "--priority": true, "--export": true,
	"--ntasks-per-node": true, "--gpus-per-task": true, "--gres": true}

// sbatchBoolFlags: sbatch's flags that take no value.
var sbatchBoolFlags = map[string]bool{"--preemptible": true, "--allow-cross-cluster": true}

// dpMaxFile bounds a script dp sends.
const dpMaxFile = 1 << 20

type dpRequest struct {
	Argv  []string          `json:"argv"`
	Cwd   string            `json:"cwd"`
	Files map[string]string `json:"files,omitempty"`
	// Stdin: dp's standard input for a command that takes it (exec -i), as
	// it was — bytes that need not be text (base64 in JSON)
	Stdin []byte `json:"stdin,omitempty"`
	// Env: the shell's environment, for a job's submit (sbatch's
	// --export=ALL), less the session's own
	Env map[string]string `json:"env,omitempty"`
}

// dpEnvMax bounds the environment dp sends with a submit.
const dpEnvMax = 64 << 10

// envName: a variable name a job may take (a plain identifier).
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// dpEnvSkip: the session's own variables, and a rank's (a job's own
// rank submitting another), which a job does not take along.
func dpEnvSkip(k string) bool {
	switch k {
	case "HOME", "USER", "LOGNAME", "PWD", "OLDPWD", "SHELL", "SHLVL", "HOSTNAME", "TERM", "MAIL", "_",
		"RANK", "NODE_RANK", "LOCAL_RANK", "WORLD_SIZE", "MASTER_ADDR", "MASTER_PORT",
		"ROLE", "ROLE_INDEX", "ROLE_SIZE", "ROLES":
		return true
	}
	for _, p := range []string{"SSH_", "KUBERNETES_", "DEVPOD_", "SUPERVISOR_"} {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// dpEnv: of environ, what a job submitted by argv takes along — for
// job submit and sbatch only, at most dpEnvMax of it (nil: none).
func dpEnv(argv, environ []string) map[string]string {
	submit := (len(argv) > 0 && (argv[0] == "sbatch" || argv[0] == "srun")) || (len(argv) > 1 && (argv[0] == "job" || argv[0] == "jobs") && argv[1] == "submit")
	if !submit {
		return nil
	}
	out, size := map[string]string{}, 0
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !envName.MatchString(k) || dpEnvSkip(k) || size+len(k)+len(v) > dpEnvMax {
			continue
		}
		size += len(k) + len(v)
		out[k] = v
	}
	return out
}

// Run is dp (or sbatch, squeue, scancel: name) with args — inside a
// DevPod as it, or, DEVPOD_TOKEN set, anywhere as that personal access
// token (a CI pipeline's), at the console DEVPOD_URL says.
func Run(name string, args []string) int {
	pat, url := strings.TrimSpace(os.Getenv("DEVPOD_TOKEN")), strings.TrimSpace(os.Getenv("DEVPOD_URL"))
	_, inDevPod := os.Stat(dpTokenPath)
	if useToken(pat, url, inDevPod == nil) {
		return runWithToken(name, args, url, pat, os.Stdin, os.Stdout, os.Stderr)
	}
	// a rank's job exec: straight to the peer, from here (exec.go)
	if localJobExec(name, args, envMap(os.Environ())) {
		return jobExecHere(args[2:])
	}
	b, err := os.ReadFile(config.ConfigPath)
	tok, terr := os.ReadFile(dpTokenPath)
	if err != nil || terr != nil {
		fmt.Fprintf(os.Stderr, "%s: works inside a DevPod with telemetry on (ask an admin)\n", name)
		return 1
	}
	var c config.Config
	if err := json.Unmarshal(b, &c); err != nil || c.DevPodUID == "" || c.IngestURL == "" {
		fmt.Fprintf(os.Stderr, "%s: %s does not say where the console is\n", name, config.ConfigPath)
		return 1
	}
	cwd, _ := os.Getwd()
	argv, files, wantsStdin, err := dpArgs(name, args, cwd, os.ReadFile)
	if err == nil {
		files, err = withStdin(wantsStdin, files, os.Stdin) // -f -, --script -
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		return 2
	}
	base, token := dpBase(c.IngestURL), strings.TrimSpace(string(tok))
	dio := dpIO{in: os.Stdin, out: os.Stdout, err: os.Stderr}
	// a job it stays with: attached to its ranks, when the console's
	// attach is reachable from here (dp_attach.go)
	if attachable(argv) && probeAttach(base, c.DevPodUID, token) {
		dio.attach = true
		dio.tty = term.IsTerminal(0) && term.IsTerminal(1)
		dio.term = os.Getenv("TERM")
	}
	// wait --running … --port N: the console waits until the replicas have
	// started and says where they are; the port is tried from here
	if sent, port, timeout, ok := dpPortWait(argv); ok {
		var deadline time.Time
		if timeout > 0 {
			deadline = time.Now().Add(timeout)
		}
		var addrs bytes.Buffer
		dio.out = &addrs
		if code := dpCall(base, c.DevPodUID, token, sent, cwd, files, dpEnv(sent, os.Environ()), dio); code != 0 {
			return code
		}
		dial := func(addr string) error {
			conn, err := net.DialTimeout("tcp", net.JoinHostPort(addr, strconv.Itoa(port)), 3*time.Second)
			if err == nil {
				_ = conn.Close()
			}
			return err
		}
		if left := waitPorts(strings.Fields(addrs.String()), port, deadline, time.Second, dial); len(left) > 0 {
			fmt.Fprintf(os.Stderr, "%s: timed out waiting for port %d at %s\n", name, port, strings.Join(left, ", "))
			return 124
		}
		return 0
	}
	return dpCall(base, c.DevPodUID, token, argv, cwd, files, dpEnv(argv, os.Environ()), dio)
}

// dpPortWait: argv is a wait for replicas to have started with a port to
// accept connections too (wait / job wait, --running, --port N) — the
// command line the console is sent (the port taken out, --addrs added: it
// then prints where the replicas are), the port, and --timeout's time.
func dpPortWait(argv []string) (sent []string, port int, timeout time.Duration, ok bool) {
	i := 0
	if len(argv) > 0 && (argv[0] == "job" || argv[0] == "jobs") {
		i = 1
	}
	if len(argv) <= i || argv[i] != "wait" {
		return nil, 0, 0, false
	}
	running := false
	for k := 0; k < len(argv); k++ {
		a := argv[k]
		switch {
		case a == "--port" && k+1 < len(argv):
			port, _ = strconv.Atoi(argv[k+1])
			k++
			continue
		case strings.HasPrefix(a, "--port="):
			port, _ = strconv.Atoi(strings.TrimPrefix(a, "--port="))
			continue
		case a == "--running":
			running = true
		case a == "--timeout" && k+1 < len(argv):
			timeout, _ = time.ParseDuration(argv[k+1])
		case strings.HasPrefix(a, "--timeout="):
			timeout, _ = time.ParseDuration(strings.TrimPrefix(a, "--timeout="))
		}
		sent = append(sent, a)
	}
	if !running || port <= 0 || port > 65535 {
		return nil, 0, 0, false
	}
	return append(sent, "--addrs"), port, timeout, true
}

// waitPorts tries port at each of addrs (dial), again every pause, until
// all accept a connection or deadline passes (zero: none): those that
// never did.
func waitPorts(addrs []string, port int, deadline time.Time, pause time.Duration, dial func(addr string) error) []string {
	left := append([]string{}, addrs...)
	for {
		var still []string
		for _, a := range left {
			if dial(a) != nil {
				still = append(still, a)
			}
		}
		if left = still; len(left) == 0 {
			return nil
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			return left
		}
		time.Sleep(pause)
	}
}

// dpBase: the console's address from the DevPod's ingest URL.
func dpBase(ingestURL string) string {
	return strings.TrimSuffix(ingestURL, "/ingest/v1/batch")
}

// isExec: argv is exec, or job exec.
func isExec(argv []string) bool {
	return (len(argv) > 0 && argv[0] == "exec") || (len(argv) > 1 && (argv[0] == "job" || argv[0] == "jobs") && argv[1] == "exec")
}

// dpArgs: the command line the console runs for name and args, the files
// it names (sbatch's script; job submit's --script and -f), read relative
// to cwd — and stdin: one of them is "-", standard input (withStdin).
func dpArgs(name string, args []string, cwd string, read func(string) ([]byte, error)) (argv []string, files map[string]string, stdin bool, err error) {
	argv = args
	if name != "dp" {
		argv = append([]string{name}, args...)
	}
	script, file := "", "" // file: job submit -f's YAML
	switch {
	case len(argv) > 0 && argv[0] == "sbatch":
	scan:
		for i := 1; i < len(argv); i++ {
			a := argv[i]
			switch {
			case sbatchValueFlags[a]:
				i++ // its value
			case sbatchBoolFlags[a], strings.Contains(a, "="), len(a) > 2 && a[0] == '-' && a[1] != '-' && sbatchValueFlags[a[:2]]:
				// a flag and its value in one word (-N2, --nodes=2)
			case strings.HasPrefix(a, "-") && a != "-":
				// one sbatch does not have: the console says so; what
				// follows may be its value, not the script
				break scan
			default:
				script = a
				break scan
			}
		}
	case len(argv) > 1 && (argv[0] == "job" || argv[0] == "jobs") && argv[1] == "submit":
		for i := 2; i < len(argv); i++ {
			if argv[i] == "--" {
				break
			}
			if v, ok := strings.CutPrefix(argv[i], "--script="); ok {
				script = v
			} else if argv[i] == "--script" && i+1 < len(argv) {
				script = argv[i+1]
			} else if v, ok := strings.CutPrefix(argv[i], "--file="); ok {
				file = v
			} else if (argv[i] == "-f" || argv[i] == "--file") && i+1 < len(argv) {
				file = argv[i+1]
			}
		}
	}
	// exec -i: what is on standard input is the command's (sent whole, as
	// the file "-")
	if isExec(argv) {
		for _, a := range argv[1:] {
			if a == "--" {
				break
			}
			if a == "-i" || a == "--stdin" {
				stdin = true
			}
		}
	}
	for _, name := range []string{script, file} {
		if name == "-" {
			stdin = true // sent as the file "-" (withStdin)
		}
		if name == "" || name == "-" {
			continue
		}
		path := name
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		b, rerr := read(path)
		if rerr != nil {
			return nil, nil, false, fmt.Errorf("cannot read %s: %v", name, rerr)
		}
		if len(b) > dpMaxFile {
			return nil, nil, false, fmt.Errorf("%s is larger than %d bytes", name, dpMaxFile)
		}
		if files == nil {
			files = map[string]string{}
		}
		files[name] = string(b)
	}
	return argv, files, stdin, nil
}

// useToken: dp runs as the personal access token tok — outside a DevPod,
// or in one when DEVPOD_URL says a console too (a token in a DevPod's
// shell alone does not take dp out of it).
func useToken(tok, url string, inDevPod bool) bool {
	return tok != "" && (url != "" || !inDevPod)
}

// runWithToken is Run outside a DevPod: as the personal access token tok,
// at the console url (its /api/cli). The command runs as over SSH: no
// DevPod it is from, nobody attached; nothing of the environment goes with
// it (a CI runner's holds its secrets) — a job takes what --env says.
func runWithToken(name string, args []string, url, tok string, stdin io.Reader, out, errw io.Writer) int {
	url = strings.TrimRight(strings.TrimSpace(url), "/")
	if url == "" {
		fmt.Fprintf(errw, "%s: DEVPOD_URL is not set: the console's address, e.g. https://devpod.example.com (DEVPOD_TOKEN is set)\n", name)
		return 1
	}
	cwd, _ := os.Getwd()
	argv, files, wantsStdin, err := dpArgs(name, args, cwd, os.ReadFile)
	if err == nil {
		files, err = withStdin(wantsStdin, files, stdin)
	}
	if err != nil {
		fmt.Fprintf(errw, "%s: %v\n", name, err)
		return 2
	}
	if _, _, _, ok := dpPortWait(argv); ok {
		fmt.Fprintf(errw, "%s: --port is tried from inside the cluster (a DevPod or a job's rank), not from here\n", name)
		return 2
	}
	return dpCall(url, "", tok, argv, "", files, nil, dpIO{out: out, err: errw})
}

// withStdin: files with what stdin holds, as the file "-" (the command
// reads it there) — when wants (dpArgs: -f -, --script -, sbatch's script
// -); else stdin is left alone (an attached rank's).
func withStdin(wants bool, files map[string]string, stdin io.Reader) (map[string]string, error) {
	if !wants || stdin == nil {
		return files, nil
	}
	b, err := io.ReadAll(io.LimitReader(stdin, dpMaxFile+1))
	if err != nil {
		return nil, fmt.Errorf("reading standard input: %v", err)
	}
	if len(b) > dpMaxFile {
		return nil, fmt.Errorf("standard input is larger than %d bytes", dpMaxFile)
	}
	if files == nil {
		files = map[string]string{}
	}
	files["-"] = string(b)
	return files, nil
}

// dpCall posts argv to the console at base — as the DevPod uid (token its
// dp credential), or, uid "", as the personal access token — and writes
// what it says back to out and errw as it comes; it returns the command's
// exit code (1 when the console refused or went away).
func dpCall(base, uid, token string, argv []string, cwd string, files, env map[string]string, dio dpIO) int {
	errw := dio.err
	call := dpRequest{Argv: argv, Cwd: cwd, Files: files, Env: env}
	if isExec(argv) {
		// its input, read as the file "-": sent as bytes
		if in, ok := files["-"]; ok {
			call.Stdin, call.Files = []byte(in), nil
		}
	}
	body, _ := json.Marshal(call)
	path := "/dp/v1/cli"
	if uid == "" {
		path = "/api/cli"
	}
	req, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(body))
	if err != nil {
		fmt.Fprintf(errw, "dp: %v\n", err)
		return 1
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if uid != "" {
		req.Header.Set("X-DevPod-UID", uid)
	}
	req.Header.Set("Content-Type", "application/json")
	if dio.attach {
		req.Header.Set("X-DP-Attach", "1")
		if dio.tty {
			req.Header.Set("X-DP-TTY", "1")
			if dio.term != "" {
				req.Header.Set("X-DP-Term", dio.term)
			}
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fmt.Fprintf(errw, "dp: the console cannot be reached: %v\n", err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		said := strings.TrimSpace(string(msg))
		var e struct{ Message string }
		if json.Unmarshal(msg, &e) == nil && e.Message != "" {
			said = e.Message
		}
		switch {
		case uid == "" && resp.StatusCode == http.StatusUnauthorized:
			fmt.Fprintf(errw, "dp: the token was refused: %s\n", said)
		case uid == "" && resp.StatusCode == http.StatusForbidden:
			fmt.Fprintf(errw, "dp: the token may not do this: %s\n", said)
		default:
			fmt.Fprintf(errw, "dp: the console refused (%d): %s\n", resp.StatusCode, said)
		}
		return 1
	}
	att := &attacher{base: base, uid: uid, token: token, io: dio}
	if dio.in != nil {
		att.stdin = &stdinRouter{in: dio.in}
	}
	rd := bufio.NewReaderSize(resp.Body, 64<<10)
	for {
		line, err := rd.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var f struct {
				O *string `json:"o"`
				E *string `json:"e"`
				// bytes that are no text, as they were (base64 in the frame)
				Ob []byte    `json:"ob"`
				Eb []byte    `json:"eb"`
				X  *int      `json:"x"`
				A  *attachTo `json:"a"`
			}
			if json.Unmarshal(line, &f) == nil {
				switch {
				case f.O != nil:
					att.say("o", *f.O)
				case f.E != nil:
					att.say("e", *f.E)
				case f.Ob != nil:
					att.say("o", string(f.Ob))
				case f.Eb != nil:
					att.say("e", string(f.Eb))
				case f.A != nil:
					att.start(*f.A)
				case f.X != nil:
					att.wait(30 * time.Second) // what the ranks wrote is out
					return *f.X
				}
			}
		}
		if err != nil {
			fmt.Fprintln(errw, "dp: the connection to the console ended")
			return 1
		}
	}
}
