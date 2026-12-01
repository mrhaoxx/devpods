// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package dpclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/mrhaoxx/devpod/internal/execline"
	"github.com/mrhaoxx/devpod/internal/jobkey"
	"github.com/mrhaoxx/devpod/internal/jobpeer"
	"github.com/mrhaoxx/devpod/internal/telemetry/config"
)

// job exec in a job's rank (design 2026-12-01): a command run in another
// replica of the same job, straight. The rank asks the cluster's own agent
// where the peer is (jobpeer: it holds the cluster's DevPods; the console
// is not asked) and connects to the peer's own sshd with the job's key
// (jobkey.Key: the ranks of a job hold it and trust it, nothing else
// does). Both sides are proved — this one by the job's key, the peer by
// the host key that key gives it (jobkey.RankHostKey) — so who may is who
// holds the key, and nothing leaves the cluster.

// localJobExec: args are a job exec to run from here — dp is in a job's rank.
func localJobExec(name string, args []string, env map[string]string) bool {
	return name == "dp" && len(args) >= 2 && args[0] != "exec" && isExec(args) && env["DEVPOD_JOB"] != ""
}

// roleEnvName: a role's name as its variables carry it (roles.EnvName —
// said again here: dp does not carry the console's packages).
func roleEnvName(role string) string {
	return strings.ToUpper(strings.ReplaceAll(role, "-", "_"))
}

// targetRank: the rank that target (ROLE or ROLE/I) or rank (--rank N, -1
// for none) names, of the job env tells this rank of.
func targetRank(env map[string]string, target string, rank int) (int, error) {
	world, _ := strconv.Atoi(env["WORLD_SIZE"])
	if target == "" {
		switch {
		case rank < 0:
			return 0, errors.New("which replica? ROLE[/I], or --rank N")
		case rank >= world:
			return 0, fmt.Errorf("the job has ranks 0 to %d", world-1)
		}
		return rank, nil
	}
	if env["ROLES"] == "" {
		return 0, errors.New("the job has no roles: name a rank with --rank N")
	}
	role, idx, numbered := strings.Cut(target, "/")
	first := 0
	for _, r := range strings.Split(env["ROLES"], ",") {
		size, _ := strconv.Atoi(env[roleEnvName(r)+"_SIZE"])
		if r != role {
			first += size
			continue
		}
		i := 0
		if numbered {
			var err error
			if i, err = strconv.Atoi(idx); err != nil {
				return 0, fmt.Errorf("%s: the replica is a number", target)
			}
		} else if size > 1 {
			return 0, fmt.Errorf("%s has %d replicas: say which (%s/0 to %s/%d)", role, size, role, role, size-1)
		}
		if i < 0 || i >= size {
			return 0, fmt.Errorf("%s has replicas 0 to %d", role, size-1)
		}
		return first + i, nil
	}
	return 0, fmt.Errorf("no role %q (the job's: %s)", role, strings.ReplaceAll(env["ROLES"], ",", ", "))
}

// jobExec is one `job exec` from a rank: where it finds what it needs.
type jobExec struct {
	env map[string]string
	in  io.Reader // dp's standard input (passed on with -i)
	out io.Writer
	err io.Writer
	// key reads the job's key; find asks where a rank of the job is; run
	// asks line of it and returns its exit code.
	key  func() ([]byte, error)
	find func(rank int) (jobpeer.Answer, error)
	run  func(peer jobpeer.Answer, key []byte, line string, in io.Reader, out, errw io.Writer) int
}

// do runs it: args are what follows "exec" — [-d] [-i] [--job ID]
// ROLE[/I] | --rank N, then -- and the command.
func (x jobExec) do(args []string) int {
	fail := func(code int, format string, a ...any) int {
		fmt.Fprintf(x.err, "dp: job exec: "+format+"\n", a...)
		return code
	}
	detach, stdin, rank, job := false, false, -1, ""
	var words, command []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		// --flag value, or --flag=value
		value := func(name string) (string, bool) {
			if v, ok := strings.CutPrefix(a, name+"="); ok {
				return v, true
			}
			if a == name && i+1 < len(args) {
				i++
				return args[i], true
			}
			return "", false
		}
		if a == "--" {
			command = args[i+1:]
			break
		}
		if v, ok := value("--job"); ok {
			job = v
			continue
		}
		if v, ok := value("--rank"); ok {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return fail(2, "--rank takes a number")
			}
			rank = n
			continue
		}
		switch {
		case a == "-d" || a == "--detach":
			detach = true
		case a == "-i" || a == "--stdin":
			stdin = true
		case strings.HasPrefix(a, "-"):
			return fail(2, "unknown option %s", a)
		default:
			words = append(words, a)
		}
	}
	// a job named (--job, as peers and wait take it): this rank's own
	if own := x.env["DEVPOD_JOB"]; job != "" && job != own {
		return fail(1, "in a job's rank dp reaches its own job's replicas only (%s) — give the job a token (DEVPOD_URL, DEVPOD_TOKEN) for more", own)
	}
	target := ""
	switch {
	case len(words) > 1:
		return fail(2, "one replica at a time (ROLE[/I], or --rank N)")
	case len(words) == 1 && rank >= 0:
		return fail(2, "a replica by its role or by --rank, not both")
	case len(words) == 1:
		target = words[0]
	}
	n, err := targetRank(x.env, target, rank)
	if err != nil {
		return fail(2, "%v", err)
	}
	if len(command) == 0 {
		return fail(2, "no command (… -- command)")
	}
	key, err := x.key()
	if err != nil {
		return fail(1, "this rank has no key of its job (%v): the cluster's controller is too old for job exec", err)
	}
	peer, err := x.find(n)
	if err != nil {
		return fail(255, "%v", err)
	}
	var in io.Reader
	if stdin && !detach {
		in = x.in
	}
	return x.run(peer, key, execline.Command(command, detach), in, x.out, x.err)
}

// askAgent asks the cluster's own agent where rank of this rank's job is
// (jobpeer): the listener this DevPod's telemetry and dp calls go to is
// the agent's, in the cluster, and it answers this itself.
func askAgent(rank int) (jobpeer.Answer, error) {
	var none jobpeer.Answer
	c, err := config.LoadConfig(config.ConfigPath)
	if err != nil || c.DevPodUID == "" || c.IngestURL == "" {
		return none, errors.New("this DevPod is not told where the cluster's agent is")
	}
	req, err := http.NewRequest(http.MethodGet, dpBase(c.IngestURL)+jobpeer.Path+"?rank="+strconv.Itoa(rank), nil)
	if err != nil {
		return none, err
	}
	req.Header.Set("X-DevPod-UID", c.DevPodUID)
	if tok, err := os.ReadFile(dpTokenPath); err == nil {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(tok)))
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return none, fmt.Errorf("the cluster's agent cannot be asked where the replica is: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusMethodNotAllowed, http.StatusBadGateway:
		// an agent of before passes every dp call on, and only POSTs
		return none, errors.New("the cluster's agent is too old for job exec (it does not say where a replica is)")
	default:
		return none, fmt.Errorf("the cluster's agent: %s", strings.TrimSpace(string(body)))
	}
	var a jobpeer.Answer
	if err := json.Unmarshal(body, &a); err != nil || a.Addr == "" || a.DevPod == "" {
		return none, errors.New("the cluster's agent gave no address")
	}
	return a, nil
}

// sshRun asks line of peer's sshd as root with the job's key and returns
// the command's exit code — 255, with the reason, when it could not be
// asked. What listens at the address must have the host key the job's key
// gives that rank: one who listens in its place is not spoken to. ctx
// ending tells the command to end (execline.Run).
func sshRun(ctx context.Context, peer jobpeer.Answer, key []byte, line string, in io.Reader, out, errw io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(errw, "dp: job exec: %s (%s): %v\n", peer.DevPod, peer.Addr, err)
		return 255
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return fail(fmt.Errorf("the job's key: %w", err))
	}
	_, hostLine, err := jobkey.RankHostKey(key, peer.DevPod)
	if err != nil {
		return fail(err)
	}
	host, _, _, _, err := ssh.ParseAuthorizedKey(hostLine)
	if err != nil {
		return fail(err)
	}
	client, err := ssh.Dial("tcp", peer.Addr, &ssh.ClientConfig{
		User: "root", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, Timeout: 10 * time.Second,
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
		HostKeyCallback: func(hostname string, remote net.Addr, k ssh.PublicKey) error {
			if ssh.FixedHostKey(host)(hostname, remote, k) != nil {
				return fmt.Errorf("what listens there is not the job's replica %s (its host key is another's): nothing was sent", peer.DevPod)
			}
			return nil
		},
	})
	if err != nil {
		return fail(err)
	}
	code, err := execline.Run(ctx, client, line, in, out, errw)
	if err != nil {
		return fail(err)
	}
	return code
}

// envMap is environ as a map.
func envMap(environ []string) map[string]string {
	out := make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}

// jobExecHere runs a rank's job exec with this process's own; Ctrl-C, or
// the rank being ended, tells the peer's command to end.
func jobExecHere(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return jobExec{
		env: envMap(os.Environ()), in: os.Stdin, out: os.Stdout, err: os.Stderr,
		key:  func() ([]byte, error) { return os.ReadFile(jobkey.Path) },
		find: askAgent,
		run: func(peer jobpeer.Answer, key []byte, line string, in io.Reader, out, errw io.Writer) int {
			return sshRun(ctx, peer, key, line, in, out, errw)
		},
	}.do(args)
}
