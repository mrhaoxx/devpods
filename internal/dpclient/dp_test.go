// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

package dpclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// dp posts what it was asked, as its DevPod, and writes back what the
// console says, as it says it; it exits as the command did.
func TestDPCall(t *testing.T) {
	var got dpRequest
	var auth, uid string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/dp/v1/cli" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		auth, uid = r.Header.Get("Authorization"), r.Header.Get("X-DevPod-UID")
		_ = json.NewDecoder(r.Body).Decode(&got)
		fmt.Fprintln(w, `{"o":"hi\n"}`)
		fmt.Fprintln(w, `{"e":"warn\n"}`)
		fmt.Fprintln(w, `{"x":3}`)
	}))
	defer srv.Close()
	var out, errw bytes.Buffer
	code := dpCall(srv.URL, "uid-1", "tok", []string{"job", "list"}, "/home/a", map[string]string{"t.sh": "echo"}, nil, dpIO{out: &out, err: &errw})
	if code != 3 || out.String() != "hi\n" || errw.String() != "warn\n" {
		t.Fatalf("exit %d out %q err %q", code, out.String(), errw.String())
	}
	if auth != "Bearer tok" || uid != "uid-1" || !reflect.DeepEqual(got.Argv, []string{"job", "list"}) || got.Cwd != "/home/a" || got.Files["t.sh"] != "echo" {
		t.Fatalf("sent %q %q %+v", auth, uid, got)
	}
	// refused: said, exit 1
	refuse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "not a DevPod's dp", http.StatusUnauthorized)
	}))
	defer refuse.Close()
	errw.Reset()
	if code := dpCall(refuse.URL, "uid-1", "tok", []string{"whoami"}, "/", nil, nil, dpIO{out: &out, err: &errw}); code != 1 || !bytes.Contains(errw.Bytes(), []byte("not a DevPod's dp")) {
		t.Fatalf("refused: %d %q", code, errw.String())
	}
}

// sbatch, squeue and scancel are themselves; dp passes what follows it.
// The script a command names goes with it.
func TestDPArgvAndFiles(t *testing.T) {
	read := func(p string) ([]byte, error) {
		if p == "/w/train.sh" {
			return []byte("#!/bin/bash\n#SBATCH -N 2\n"), nil
		}
		return nil, errors.New("no such file")
	}
	argv, files, _, err := dpArgs("sbatch", []string{"-N", "2", "-t", "1:00:00", "train.sh", "--lr", "1"}, "/w", read)
	if err != nil || !reflect.DeepEqual(argv, []string{"sbatch", "-N", "2", "-t", "1:00:00", "train.sh", "--lr", "1"}) || files["train.sh"] != "#!/bin/bash\n#SBATCH -N 2\n" {
		t.Fatalf("sbatch: %v %v %v", argv, files, err)
	}
	argv, files, _, err = dpArgs("dp", []string{"job", "submit", "--script=train.sh", "-N", "1"}, "/w", read)
	if err != nil || !reflect.DeepEqual(argv, []string{"job", "submit", "--script=train.sh", "-N", "1"}) || files["train.sh"] == "" {
		t.Fatalf("dp job submit --script: %v %v %v", argv, files, err)
	}
	if argv, files, _, err := dpArgs("squeue", []string{"--me"}, "/w", read); err != nil || !reflect.DeepEqual(argv, []string{"squeue", "--me"}) || len(files) != 0 {
		t.Fatalf("squeue: %v %v %v", argv, files, err)
	}
	if _, files, _, err := dpArgs("sbatch", []string{"-p", "gpu", "--allow-cross-cluster", "train.sh"}, "/w", read); err != nil || len(files) != 1 {
		t.Fatalf("sbatch --allow-cross-cluster: %v %v", files, err)
	}
	if !slices.Contains(Names, "sinfo") {
		t.Fatalf("dp does not answer as sinfo: %v", Names)
	}
	if argv, _, _, err := dpArgs("sinfo", nil, "/w", read); err != nil || !reflect.DeepEqual(argv, []string{"sinfo"}) {
		t.Fatalf("sinfo: %v %v", argv, err)
	}
	if _, _, _, err := dpArgs("sbatch", []string{"missing.sh"}, "/w", read); err == nil {
		t.Fatal("a script that cannot be read is sent")
	}
	// the per-rank and model options skip their values too
	if _, files, _, err := dpArgs("sbatch", []string{"--ntasks-per-node", "2", "--gres", "gpu:a100:4", "--gpus-per-task", "1", "train.sh"}, "/w", read); err != nil || files["train.sh"] == "" {
		t.Fatalf("sbatch --ntasks-per-node --gres --gpus-per-task: %v %v", files, err)
	}
	// all of sbatch's value flags skip their value
	if _, files, _, err := dpArgs("sbatch", []string{"--ntasks", "2", "train.sh"}, "/w", read); err != nil || files["train.sh"] == "" {
		t.Fatalf("--ntasks: %v %v", files, err)
	}
	// an option sbatch does not have goes to the console as it is (it
	// says which): its value is not taken for the script
	if argv, files, _, err := dpArgs("sbatch", []string{"--mem", "4G", "train.sh"}, "/w", read); err != nil || len(files) != 0 || len(argv) != 4 {
		t.Fatalf("--mem: %v %v %v", argv, files, err)
	}
}

func TestDPBase(t *testing.T) {
	if b := dpBase("http://a:8081/ingest/v1/batch"); b != "http://a:8081" {
		t.Fatalf("base %q", b)
	}
}

// A job's submit (job submit, sbatch) takes the shell's environment along
// (sbatch's --export=ALL), less what is the session's own; other commands
// take none.
func TestDPEnv(t *testing.T) {
	environ := []string{"HOME=/root", "PATH=/opt/conda/bin:/usr/bin", "OMP_NUM_THREADS=8", "SSH_TTY=/dev/pts/0", "DEVPOD_JOB=old",
		"SUPERVISOR_JOB=true", "KUBERNETES_SERVICE_HOST=10.0.0.1", "PWD=/w", "SHLVL=2", "_=/usr/bin/dp", "bad-name=1", "LANG=C.UTF-8"}
	got := dpEnv([]string{"sbatch", "x.sh"}, environ)
	want := map[string]string{"PATH": "/opt/conda/bin:/usr/bin", "OMP_NUM_THREADS": "8", "LANG": "C.UTF-8"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sbatch: %v", got)
	}
	if got := dpEnv([]string{"job", "submit", "--", "true"}, environ); !reflect.DeepEqual(got, want) {
		t.Fatalf("job submit: %v", got)
	}
	if got := dpEnv([]string{"squeue"}, environ); got != nil {
		t.Fatalf("squeue: %v", got)
	}
	big := []string{"HUGE=" + strings.Repeat("x", 70<<10), "SMALL=1"}
	if got := dpEnv([]string{"sbatch"}, big); got["HUGE"] != "" || got["SMALL"] != "1" {
		t.Fatalf("over the size: %v", got)
	}
}

// dp sends the YAML job submit -f names, as it sends a script.
func TestDpArgsJobFile(t *testing.T) {
	read := func(p string) ([]byte, error) { return []byte("content of " + p), nil }
	for _, args := range [][]string{{"job", "submit", "-f", "set.yaml", "--", "true"}, {"job", "submit", "--file=set.yaml"}, {"job", "submit", "--file", "set.yaml"}} {
		_, files, _, err := dpArgs("dp", args, "/w", read)
		if err != nil || files["set.yaml"] != "content of /w/set.yaml" {
			t.Fatalf("%v: %v %v", args, files, err)
		}
	}
	// standard input is not a file of the DevPod's
	if _, files, _, err := dpArgs("dp", []string{"job", "submit", "-f", "-"}, "/w", read); err != nil || len(files) != 0 {
		t.Fatalf("-f -: %v %v", files, err)
	}
	// a script and the YAML: both go
	if _, files, _, _ := dpArgs("dp", []string{"job", "submit", "-f", "a.yaml", "--script", "b.sh"}, "/w", read); len(files) != 2 {
		t.Fatalf("both: %v", files)
	}
}

// dp wait --running … --port N: the console waits for the replicas to
// have started and says where they are; dp tries the port from here.
func TestDpPortWait(t *testing.T) {
	out, port, timeout, ok := dpPortWait([]string{"job", "wait", "--running", "ps", "--port", "6379", "--timeout", "30s", "db"})
	if !ok || port != 6379 || timeout != 30*time.Second || !reflect.DeepEqual(out, []string{"job", "wait", "--running", "ps", "--timeout", "30s", "db", "--addrs"}) {
		t.Fatalf("%v %d %s %v", out, port, timeout, ok)
	}
	if out, port, _, ok := dpPortWait([]string{"wait", "--running", "--port=80"}); !ok || port != 80 || !reflect.DeepEqual(out, []string{"wait", "--running", "--addrs"}) {
		t.Fatalf("%v %d %v", out, port, ok)
	}
	for _, argv := range [][]string{{"job", "wait", "--running", "ps"}, {"job", "submit", "--port", "1"}, {"squeue"}, {"wait", "--port", "x", "--running"}} {
		if _, _, _, ok := dpPortWait(argv); ok {
			t.Fatalf("%v is not a port wait", argv)
		}
	}
	// tried until each accepts: the second address opens late
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	p := l.Addr().(*net.TCPAddr).Port
	tries := 0
	dial := func(addr string) error {
		tries++
		if strings.HasPrefix(addr, "late") && tries < 4 {
			return errors.New("refused")
		}
		c, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", p), time.Second)
		if err == nil {
			_ = c.Close()
		}
		return err
	}
	if left := waitPorts([]string{"a", "late"}, p, time.Now().Add(5*time.Second), 10*time.Millisecond, dial); len(left) != 0 || tries < 4 {
		t.Fatalf("left %v after %d tries", left, tries)
	}
	// it gives up, saying which
	never := func(string) error { return errors.New("refused") }
	if left := waitPorts([]string{"a"}, p, time.Now().Add(50*time.Millisecond), 10*time.Millisecond, never); !reflect.DeepEqual(left, []string{"a"}) {
		t.Fatalf("left %v", left)
	}
}

// With a personal access token dp works outside a DevPod: it posts to the
// console's /api/cli as the token, sends what -f - and --script - read on
// its standard input, no environment and no working directory, and says a
// refusal in words.
func TestRunWithToken(t *testing.T) {
	var got struct {
		path, auth, uid string
		body            map[string]any
	}
	answer := func(w http.ResponseWriter) {
		_, _ = w.Write([]byte(`{"o":"submitted job abc12\n"}` + "\n" + `{"e":"job abc12: done\n"}` + "\n" + `{"x":3}` + "\n"))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.path, got.auth, got.uid = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-DevPod-UID")
		got.body = nil
		_ = json.NewDecoder(r.Body).Decode(&got.body)
		if got.auth == "Bearer dpt_bad_x" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"UNAUTHORIZED","message":"invalid token"}`))
			return
		}
		answer(w)
	}))
	defer srv.Close()
	var out, errw bytes.Buffer
	in := strings.NewReader("kind: DevPod\n")
	code := runWithToken("dp", []string{"job", "submit", "-f", "-", "--", "true"}, srv.URL+"/", "dpt_ok_x", in, &out, &errw)
	if code != 3 || out.String() != "submitted job abc12\n" || errw.String() != "job abc12: done\n" {
		t.Fatalf("%d %q %q", code, out.String(), errw.String())
	}
	files, _ := got.body["files"].(map[string]any)
	if got.path != "/api/cli" || got.auth != "Bearer dpt_ok_x" || got.uid != "" || files["-"] != "kind: DevPod\n" || got.body["env"] != nil || got.body["cwd"] != "" {
		t.Fatalf("sent %s %q uid %q body %v", got.path, got.auth, got.uid, got.body)
	}
	// sbatch's script from standard input too
	out.Reset()
	runWithToken("sbatch", []string{"-N", "1", "-"}, srv.URL, "dpt_ok_x", strings.NewReader("#!/bin/bash\necho hi\n"), &out, &errw)
	if argv, _ := got.body["argv"].([]any); len(argv) != 4 || argv[0] != "sbatch" {
		t.Fatalf("argv %v", got.body["argv"])
	}
	// refused, said in words
	errw.Reset()
	if code := runWithToken("dp", []string{"whoami"}, srv.URL, "dpt_bad_x", nil, &out, &errw); code != 1 || !strings.Contains(errw.String(), "token") || !strings.Contains(errw.String(), "invalid token") {
		t.Fatalf("refused: %d %q", code, errw.String())
	}
	// no console said
	errw.Reset()
	if code := runWithToken("dp", []string{"whoami"}, "", "dpt_ok_x", nil, &out, &errw); code != 1 || !strings.Contains(errw.String(), "DEVPOD_URL") {
		t.Fatalf("no URL: %d %q", code, errw.String())
	}
	// a console that cannot be reached
	errw.Reset()
	if code := runWithToken("dp", []string{"whoami"}, "http://127.0.0.1:1", "dpt_ok_x", nil, &out, &errw); code != 1 || !strings.Contains(errw.String(), "cannot be reached") {
		t.Fatalf("unreachable: %d %q", code, errw.String())
	}
	// --port is tried from inside the cluster only
	errw.Reset()
	if code := runWithToken("dp", []string{"job", "wait", "--running", "ps", "--port", "80", "--job", "abc12"}, srv.URL, "dpt_ok_x", nil, &out, &errw); code != 2 || !strings.Contains(errw.String(), "--port") {
		t.Fatalf("--port outside: %d %q", code, errw.String())
	}
}

// Standard input is read for what dp sends only when the file or script
// it names is "-": not for a command run on the ranks that names "-"
// itself (srun grep -f -, srun tar -x -f -), nor an argument of a script.
func TestStdinOnlyForItsOwnFile(t *testing.T) {
	read := func(p string) ([]byte, error) { return []byte("x"), nil }
	for _, c := range []struct {
		name string
		args []string
		want bool
	}{
		{"dp", []string{"job", "submit", "-f", "-"}, true},
		{"dp", []string{"job", "submit", "--file=-", "--", "true"}, true},
		{"dp", []string{"job", "submit", "--script", "-"}, true},
		{"sbatch", []string{"-N", "1", "-"}, true},
		{"srun", []string{"grep", "-f", "-", "data"}, false},
		{"srun", []string{"tar", "-x", "-f", "-"}, false},
		{"sbatch", []string{"run.sh", "-"}, false},
		{"dp", []string{"job", "submit", "-f", "a.yaml", "--", "grep", "-f", "-"}, false},
		{"dp", []string{"job", "submit", "--title", "-", "--", "true"}, false},
	} {
		_, _, wants, err := dpArgs(c.name, c.args, "/w", read)
		if err != nil || wants != c.want {
			t.Errorf("%s %v: wants stdin %v (%v), want %v", c.name, c.args, wants, err, c.want)
		}
	}
	// what is read goes as the file "-"; nothing read when not wanted
	files, err := withStdin(true, nil, strings.NewReader("doc"))
	if err != nil || files["-"] != "doc" {
		t.Fatalf("%v %v", files, err)
	}
	if files, _ := withStdin(false, nil, strings.NewReader("doc")); files != nil {
		t.Fatalf("read when not wanted: %v", files)
	}
}

// DEVPOD_TOKEN alone in a DevPod's shell does not take dp out of the
// DevPod: with a console of its own (DEVPOD_URL) it does, as outside one.
func TestUseToken(t *testing.T) {
	for _, c := range []struct {
		tok, url string
		inDevPod bool
		want     bool
	}{{"", "", true, false}, {"dpt_x", "", true, false}, {"dpt_x", "https://c", true, true}, {"dpt_x", "", false, true}, {"", "https://c", false, false}} {
		if got := useToken(c.tok, c.url, c.inDevPod); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// exec -i (before --) sends what is on standard input with the command;
// without it, or with -i after --, standard input is not read.
func TestDPArgsExecStdin(t *testing.T) {
	for line, want := range map[string]bool{
		"exec -i dev -- cat":                   true,
		"exec --stdin dev -- cat":              true,
		"job exec -i --job abc build -- cat":   true,
		"exec dev -- cat":                      false,
		"exec dev -- grep -i x":                false,
		"job exec --job abc build -- sh -c -i": false,
		"job submit -- exec -i":                false,
	} {
		_, _, stdin, err := dpArgs("dp", strings.Fields(line), "/", func(string) ([]byte, error) { return nil, nil })
		if err != nil || stdin != want {
			t.Errorf("%q: stdin %v (%v), want %v", line, stdin, err, want)
		}
	}
}
