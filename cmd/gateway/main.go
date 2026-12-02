// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Command devpod-gateway is the DevPod SSH gateway.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"text/template"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/audit"
	"github.com/mrhaoxx/devpod/internal/gateway"
	"github.com/mrhaoxx/devpod/internal/gpures"
	"github.com/mrhaoxx/devpod/internal/gwlink"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(devpodv1alpha1.AddToScheme(scheme))
}

// version is set at build time.
var version = "dev"

func main() {
	var (
		listenAddr          string
		hostKeyDir          string
		devpodNamespace     string
		metricsAddr         string
		ldapSecretDir       string
		httpListenAddr      string
		httpBaseDomain      string
		httpSubdomainSuffix string
		httpAuthKeyFile     string
		httpLoginURL        string
		sessionGrace        time.Duration
		gcName              string
		af                  auditFlags
	)
	flag.StringVar(&listenAddr, "listen", ":22", "TCP address to listen on")
	flag.StringVar(&hostKeyDir, "host-key-dir", "/etc/devpod/gateway",
		"directory containing ssh_host_ed25519_key (the gateway host key) and a nested internal/ssh_host_ed25519_key (the gateway's outbound signing key)")
	flag.StringVar(&devpodNamespace, "devpod-namespace", "devpods",
		"namespace where DevPod objects live")
	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080",
		"address for the Prometheus /metrics endpoint")
	flag.StringVar(&ldapSecretDir, "ldap-secret-dir", "/etc/devpod/gateway/ldap",
		"directory holding the LDAP CA bundle ('ca.crt') and bind password ('password'). Required when GatewayConfig.spec.ldap is set.")
	flag.StringVar(&httpListenAddr, "http-listen", "",
		"HTTP reverse proxy listen address (e.g. :8090). Disabled when empty.")
	flag.StringVar(&httpBaseDomain, "http-base-domain", "",
		"base domain for HTTP proxy routing, e.g. ktaas.approaching-ai.com")
	flag.StringVar(&httpSubdomainSuffix, "http-subdomain-suffix", "",
		"fixed suffix stripped from subdomain before parsing, e.g. -dev for {name}-{port}-dev.{base}")
	flag.StringVar(&httpAuthKeyFile, "http-auth-key-file", "",
		"key shared with the webui that signs HTTP proxy tickets and cookies; without it only public ports are served")
	flag.StringVar(&httpLoginURL, "http-login-url", "",
		"webui URL a browser is sent to for access to a private port, e.g. https://devpod.example.com/http-auth")
	cf := addCLIFlags(flag.CommandLine)
	hf := addHubFlags(flag.CommandLine)
	flag.StringVar(&gcName, "gateway-config-name", "default", "name of the cluster-scoped GatewayConfig this gateway reads")
	flag.DurationVar(&sessionGrace, "shutdown-session-grace", 60*time.Second,
		"on SIGTERM, how long open sessions may continue before they are closed")
	flag.StringVar(&af.s3Endpoint, "audit-s3-endpoint", "", "audit S3 endpoint URL (empty = AWS)")
	flag.StringVar(&af.s3Bucket, "audit-s3-bucket", "devpod-audit", "audit S3 bucket")
	flag.StringVar(&af.s3Region, "audit-s3-region", "us-east-1", "audit S3 region")
	flag.BoolVar(&af.s3PathStyle, "audit-s3-path-style", true, "use path-style S3 addressing")
	flag.StringVar(&af.s3CredsDir, "audit-s3-credentials-dir", "", "directory with files access-key and secret-key")
	flag.StringVar(&af.chURL, "audit-clickhouse-url", "", "audit ClickHouse URL, e.g. clickhouse://host:9000 (empty disables audit recording)")
	flag.StringVar(&af.chDatabase, "audit-clickhouse-database", "devpod_audit", "audit ClickHouse database")
	flag.StringVar(&af.chCredsDir, "audit-clickhouse-credentials-dir", "", "directory with files username and password")
	flag.StringVar(&af.spoolDir, "audit-spool-dir", "/var/spool/devpod-audit", "local spool directory for audit data")
	flag.StringVar(&af.spoolMax, "audit-spool-max-bytes", "21474836480", "spool size limit: bytes or a quantity such as 20Gi")
	flag.DurationVar(&af.drainTimeout, "audit-drain-timeout", 220*time.Second, "on shutdown, how long to keep uploading spooled audit data")
	flag.StringVar(&af.liveListen, "audit-live-listen", "", "address of the internal live session view endpoint for webui (empty disables it)")
	flag.StringVar(&af.liveKeyFile, "audit-live-key-file", "", "file with the key webui presents to the live endpoint")
	gpuResources := flag.String("gpu-resources", "", "the extended resources that are GPUs, the default kind first: resource=Label,… (default: nvidia.com/gpu=NVIDIA, mthreads.com/gpu=Moore Threads, metax-tech.com/gpu=MetaX)")
	flag.Parse()
	if err := gpures.Set(*gpuResources); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	metricsReg := prometheus.NewRegistry()
	gateway.MustRegisterMetrics(metricsReg)
	audit.MustRegisterMetrics(metricsReg)
	go func() {
		mux := http.NewServeMux()
		mux.Handle("/metrics", promhttp.HandlerFor(metricsReg, promhttp.HandlerOpts{}))
		server := &http.Server{Addr: metricsAddr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		slog.Info("metrics_listening", "addr", metricsAddr)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("metrics_server", "err", err)
		}
	}()

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	hostSigner, internalSigner, err := loadKeys(hostKeyDir)
	if err != nil {
		slog.Error("load_keys", "err", err)
		os.Exit(1)
	}

	cfg, err := ctrl.GetConfig()
	if err != nil {
		slog.Error("load_kubeconfig", "err", err)
		os.Exit(1)
	}

	clientset, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		slog.Error("create_clientset", "err", err)
		os.Exit(1)
	}

	c, err := newCachedClient(ctx, cfg)
	if err != nil {
		slog.Error("cache", "err", err)
		os.Exit(1)
	}
	// Pods are read one at a time, uncached, for the machine a session is
	// on: the gateway may read Pods of the DevPod namespace, no more
	pods, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		slog.Error("pods_client", "err", err)
		os.Exit(1)
	}

	gw, err := loadGatewayConfig(ctx, c, gcName)
	if err != nil {
		slog.Error("load_gatewayconfig", "err", err)
		os.Exit(1)
	}

	proxyKeys := map[string]string{}
	for _, k := range gw.Spec.TrustedProxyKeys {
		pk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(k.Pubkey))
		if err != nil {
			slog.Error("parse_trusted_proxy_key", "alias", k.Alias, "err", err)
			os.Exit(1)
		}
		proxyKeys[ssh.FingerprintSHA256(pk)] = k.Alias
	}
	slog.Info("trusted_proxy_keys_loaded", "count", len(proxyKeys))

	srcs, err := buildIdentitySources(ctx, c, gw, ldapSecretDir)
	if err != nil {
		slog.Error("build_identity_sources", "err", err)
		os.Exit(1)
	}
	authn := gateway.NewAuthenticator(c, devpodNamespace).
		WithProxyKeys(proxyKeys).
		WithSources(srcs)
	dialer := gateway.NewDialer(internalSigner)
	// a gateway of several clusters: DevPods and keys from the console,
	// the way to a DevPod through its cluster's agent
	var theHub *hub
	hubName := "" // this gateway's registered name, when it serves several clusters
	if hf.enabled() {
		if theHub, err = hf.start(ctx, clientset, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(internalSigner.PublicKey()))), authn.ProxyKeys()); err != nil {
			slog.Error("hub", "err", err)
			os.Exit(1)
		}
		authn.WithDirectory(gateway.NewConsoleDirectory(theHub.link)).WithSources(theHub.sources(srcs))
	} else {
		authn.WithDirectory(gateway.NewKubeDirectoryWithPods(c, pods, devpodNamespace))
	}
	if theHub != nil {
		hubName = *hf.name
		dialer.Net = theHub.dial
		slog.Info("gateway_of_several_clusters", "console", *hf.console, "name", *hf.name)
	}

	bannerTmpl, err := parseBanner(gw.Spec.Banner)
	if err != nil {
		slog.Error("parse_banner_template", "err", err)
		os.Exit(1)
	}

	var hp *gateway.HTTPProxy // the HTTP proxy, served once audit is wired (below)
	var serveHTTP func()
	if httpListenAddr != "" && httpBaseDomain != "" {
		hp = gateway.NewHTTPProxy(c, devpodNamespace, httpBaseDomain, httpSubdomainSuffix).WithPods(pods)
		if theHub != nil {
			hp = gateway.NewHTTPProxyWith(gateway.NewConsoleDirectory(theHub.link), httpBaseDomain, httpSubdomainSuffix)
			hp.Net = theHub.dial
		}
		hp.LoginURL = httpLoginURL
		if httpAuthKeyFile != "" {
			key, err := os.ReadFile(httpAuthKeyFile)
			if err != nil || len(bytes.TrimSpace(key)) == 0 {
				slog.Error("http_auth_key", "file", httpAuthKeyFile, "err", err)
				os.Exit(1)
			}
			hp.Key = bytes.TrimSpace(key)
		}
		httpServer := &http.Server{
			Addr:              httpListenAddr,
			Handler:           hp,
			ReadHeaderTimeout: 10 * time.Second,
		}
		serveHTTP = func() {
			go func() {
				slog.Info("http_proxy_listening", "addr", httpListenAddr, "base_domain", httpBaseDomain)
				if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					slog.Error("http_proxy", "err", err)
				}
			}()
			go func() {
				<-ctx.Done()
				_ = httpServer.Close()
			}()
		}
	}

	recorder := gateway.NewEventRecorder(c, clientset, devpodNamespace)

	if cli, err = cf.build(theHub); err != nil {
		slog.Error("cli", "err", err)
		os.Exit(1)
	}
	if cli != nil {
		slog.Info("cli_enabled", "user", cli.user, "api", cf.apiURL, "in_console", cli.hub != nil)
	}

	auditRec, err := buildRecorder(ctx, af)
	if err != nil {
		slog.Error("audit_recorder", "err", err)
		os.Exit(1)
	}
	var live http.Handler // live sessions: watched, ended
	if auditRec != nil {
		go auditRec.Run(ctx)
		slog.Info("audit_recorder_ready", "spool", af.spoolDir)
		if af.liveListen != "" {
			if live, err = startLive(ctx, auditRec, af.liveListen, af.liveKeyFile); err != nil {
				slog.Error("audit_live", "err", err)
				os.Exit(1)
			}
		}
	}
	var links net.Listener // SSH from the console's web terminal, wherever this gateway runs
	if theHub != nil {
		links = theHub.linkConsole(ctx, live)
	}
	ad := &auditDeps{cache: c, gcName: gcName, ns: devpodNamespace, rec: auditRec, tmpl: bannerTmpl, sessionGrace: sessionGrace, gatewayName: hubName}
	if hp != nil {
		if ha := ad.httpAudit(); ha != nil { // its requests are recorded as sessions are
			hp.Audit = ha
		}
		serveHTTP()
	}

	runErr := run(ctx, listenAddr, links, gw.Spec.Listen, hostSigner, authn, dialer, ad, recorder)

	if auditRec != nil {
		dctx, dcancel := context.WithTimeout(context.Background(), af.drainTimeout)
		if err := auditRec.Drain(dctx); err != nil {
			slog.Warn("audit_drain", "err", err)
		}
		dcancel()
	}

	// Drain identity sources on graceful shutdown so e.g. the LDAP
	// pooled conn is closed cleanly (server sees a TCP FIN, not the
	// kernel reclaiming the socket on process exit). crdSource has
	// no Close method; the type assertion just skips it.
	for _, src := range srcs {
		if closer, ok := src.(interface{ Close() error }); ok {
			if cerr := closer.Close(); cerr != nil {
				slog.Warn("identity_source_close", "source", src.Name(), "err", cerr)
			}
		}
	}

	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		slog.Error("run", "err", runErr)
		os.Exit(1)
	}
}

// bannerData is the field set exposed to the banner template. Every
// field is computable WITHOUT any cluster lookup so we don't trust the
// pre-auth login name beyond syntactic parsing.
type bannerData struct {
	Now      time.Time
	ClientIP string
	Login    string // raw conn.User(), e.g. "alice+smoke"
	User     string // parsed user part, "" on bad format
	Pod      string // parsed pod part, "" on bad format
	Host     string // gateway pod hostname
}

// parseBanner parses the configured template once. Empty template →
// nil (no template). Invalid template fails fast at gateway startup.
func parseBanner(tmplSrc string) (*template.Template, error) {
	if strings.TrimSpace(tmplSrc) == "" {
		return nil, nil
	}
	tmpl, err := template.New("banner").Parse(tmplSrc)
	if err != nil {
		return nil, fmt.Errorf("parse template: %w", err)
	}
	return tmpl, nil
}

// loadKeys reads the gateway's host key + internal signing key from disk.
//
// Layout (matches the Helm chart in this plan):
//
//	/etc/devpod/gateway/ssh_host_ed25519_key             — gateway host key
//	/etc/devpod/gateway/internal/ssh_host_ed25519_key    — gateway internal key
//
// The internal-key fallback path /etc/devpod/gateway/internal_key is kept
// for backward-compat with simpler dev setups.
func loadKeys(dir string) (ssh.Signer, ssh.Signer, error) {
	hostBytes, err := os.ReadFile(filepath.Join(dir, "ssh_host_ed25519_key"))
	if err != nil {
		return nil, nil, fmt.Errorf("read host key: %w", err)
	}
	host, err := ssh.ParsePrivateKey(hostBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse host key: %w", err)
	}

	candidates := []string{
		filepath.Join(dir, "internal", "ssh_host_ed25519_key"),
		filepath.Join(dir, "internal_key"),
	}
	var intBytes []byte
	var readErr error
	for _, p := range candidates {
		intBytes, readErr = os.ReadFile(p)
		if readErr == nil {
			break
		}
	}
	if readErr != nil {
		return nil, nil, fmt.Errorf("read internal key (looked in %v): %w", candidates, readErr)
	}
	internal, err := ssh.ParsePrivateKey(intBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("parse internal key: %w", err)
	}
	return host, internal, nil
}

// newCachedClient builds an informer-backed client.Reader over User and
// DevPod kinds, starts the cache, and waits for the initial list to sync.
func newCachedClient(ctx context.Context, cfg *rest.Config) (client.Reader, error) {
	cch, err := cache.New(cfg, cache.Options{Scheme: scheme})
	if err != nil {
		return nil, fmt.Errorf("create cache: %w", err)
	}

	if _, err := cch.GetInformer(ctx, &devpodv1alpha1.User{}); err != nil {
		return nil, fmt.Errorf("informer User: %w", err)
	}
	if _, err := cch.GetInformer(ctx, &devpodv1alpha1.DevPod{}); err != nil {
		return nil, fmt.Errorf("informer DevPod: %w", err)
	}
	if _, err := cch.GetInformer(ctx, &devpodv1alpha1.GatewayConfig{}); err != nil {
		return nil, fmt.Errorf("informer GatewayConfig: %w", err)
	}

	go func() { _ = cch.Start(ctx) }()
	if !cch.WaitForCacheSync(ctx) {
		return nil, errors.New("cache failed to sync")
	}
	return cch, nil
}

// loadGatewayConfig reads the GatewayConfig selected by --gateway-config-name.
// One-shot: trustedProxyKeys are frozen at startup. To roll the keys,
// the operator restarts the gateway Deployment.
func loadGatewayConfig(ctx context.Context, r client.Reader, name string) (*devpodv1alpha1.GatewayConfig, error) {
	var gc devpodv1alpha1.GatewayConfig
	if err := r.Get(ctx, types.NamespacedName{Name: name}, &gc); err != nil {
		return nil, fmt.Errorf("get gatewayconfig/%s: %w", name, err)
	}
	return &gc, nil
}

func run(ctx context.Context, addr string, links net.Listener, listen devpodv1alpha1.ListenSpec, hostSigner ssh.Signer, authn *gateway.Authenticator, dialer *gateway.Dialer, ad *auditDeps, recorder *gateway.EventRecorder) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	defer ln.Close()

	if listen.ProxyProtocol.Enabled {
		var trusted []*net.IPNet
		for _, c := range listen.ProxyProtocol.TrustedCIDRs {
			_, n, err := net.ParseCIDR(c)
			if err != nil {
				return fmt.Errorf("trusted CIDR %q: %w", c, err)
			}
			trusted = append(trusted, n)
		}
		ln = gateway.WrapProxyProtocolListener(ln, trusted, 5*time.Second)
		slog.Info("proxy_protocol_enabled", "trusted_cidrs", listen.ProxyProtocol.TrustedCIDRs)
	}

	slog.Info("listening", "addr", addr)

	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()

	g, _ := errgroup.WithContext(ctx)
	var conns sync.Map
	var connCount atomic.Uint64
	// connections to the SSH port and those the console makes over its
	// link are one kind: the same handshake, checks and recording
	serve := func(ln net.Listener) error {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return err
			}
			id := connCount.Add(1)
			slog.Info("accept", "id", id, "from", conn.RemoteAddr().String())
			conns.Store(conn, struct{}{})
			g.Go(func() error {
				defer conns.Delete(conn)
				handle(ctx, id, conn, hostSigner, authn, dialer, ad, recorder)
				return nil
			})
		}
	}
	linksDone := make(chan struct{})
	go func() {
		defer close(linksDone)
		if links != nil {
			_ = serve(links)
		}
	}()
	err = serve(ln)
	if links != nil {
		_ = links.Close()
	}
	<-linksDone // no connection is taken in while the last ones are awaited
	if errors.Is(ctx.Err(), context.Canceled) {
		return waitWithGrace(g.Wait, &conns, ad.sessionGrace)
	}
	return fmt.Errorf("accept: %w", err)
}

func handle(parent context.Context, id uint64, conn net.Conn, hostSigner ssh.Signer, authn *gateway.Authenticator, dialer *gateway.Dialer, ad *auditDeps, recorder *gateway.EventRecorder) {
	defer conn.Close()

	cfg := &ssh.ServerConfig{
		ServerVersion: "SSH-2.0-devpod-gateway",
	}
	cfg.BannerCallback = func(meta ssh.ConnMetadata) string {
		return bannerText(ad.gatewayConfig(parent), ad.tmpl, meta)
	}
	cfg.AddHostKey(hostSigner)

	cfg.PublicKeyCallback = func(meta ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		ctx, cancel := context.WithTimeout(parent, 5*time.Second)
		defer cancel()
		if perms, isCLI, err := cliAuth(ctx, authn, id, meta, key); isCLI {
			return perms, err
		}
		res, err := authn.Authenticate(ctx, meta.User(), key)
		if err != nil {
			// Classify error → short reason; figure out auth_path/alias
			// for the audit log + metric label.
			reason := classifyAuthErr(err)
			parsedUser, parsedPod, _ := gateway.ParseLoginName(meta.User())
			fp := ssh.FingerprintSHA256(key)
			ap := "direct"
			alias := ""
			if a, ok := authn.ProxyKeys().Alias(fp); ok {
				ap = "trusted_proxy"
				alias = a
			}
			// Pull the partial AuthPath off the error so the deny
			// audit row surfaces LastSourceErr (LDAP outage etc.) —
			// otherwise an LDAP failure shows up as bare
			// "user_not_found" with no upstream clue.
			var authErr *gateway.AuthError
			var lastSourceErr string
			if errors.As(err, &authErr) {
				lastSourceErr = authErr.AuthPath.LastSourceErr
			}
			slog.Warn("auth_rejected", "id", id, "login", meta.User(), "reason", err)
			gateway.AuthFailure(slog.Default(), reason, ap, alias, fp, parsedUser, parsedPod, lastSourceErr)
			gateway.AuthFailuresTotal.WithLabelValues(reason, ap).Inc()
			if parsedPod != "" {
				recorder.AuthRejected(parent, parsedPod, parsedUser, meta.RemoteAddr().String(), reason)
			}
			return nil, err
		}
		slog.Info("auth_ok", "id", id, "user", res.User, "pod", res.DevPodName, "endpoint", res.Endpoint)
		// JSON-encode AuthPath into Extensions so handle() can pick it
		// up after NewServerConn.
		apJSON, _ := json.Marshal(res.AuthPath)
		return &ssh.Permissions{
			Extensions: map[string]string{
				"devpod.io/user":      res.User,
				"devpod.io/devpod":    res.DevPodName,
				"devpod.io/endpoint":  res.Endpoint,
				"devpod.io/cluster":   res.Cluster,
				"devpod.io/node":      res.Node,
				"devpod.io/uid":       res.DevPodUID,
				"devpod.io/owner":     res.Owner,
				"devpod.io/ambiguous": strings.Join(res.Ambiguous, " "),
				"devpod.io/auth-path": string(apJSON),
				"devpod.io/pubkey-fp": ssh.FingerprintSHA256(key),
				"devpod.io/pubkey":    strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))),
			},
		}, nil
	}

	srvConn, srvChans, srvReqs, err := serverHandshake(conn, cfg)
	if err != nil {
		if errors.Is(err, errTooManyStartups) {
			slog.Warn("handshake_refused", "id", id, "from", conn.RemoteAddr().String(), "err", err)
		}
		return
	}
	defer srvConn.Close()
	if serveCLI(parent, srvConn, srvChans, srvReqs, dialer, ad) {
		return
	}

	// The key was good, but the name is one several clusters have: say
	// how to write it, and end.
	if amb := srvConn.Permissions.Extensions["devpod.io/ambiguous"]; amb != "" {
		slog.Info("auth_ambiguous", "id", id, "login", srvConn.User(), "candidates", amb)
		refuseWith(srvConn, srvChans, srvReqs, ambiguousMessage(strings.Fields(amb)))
		return
	}

	// Decode AuthPath carried via Permissions.Extensions.
	var ap gateway.AuthPath
	if raw := srvConn.Permissions.Extensions["devpod.io/auth-path"]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &ap)
	}
	// The DevPod resource name is owner-scoped ("<owner>-<pod>"), while
	// ap.Pod is the bare pod segment from the login. Events must
	// reference the resolved resource name or the recorder's DevPod
	// lookup misses and silently drops the event.
	devpodName := srvConn.Permissions.Extensions["devpod.io/devpod"]
	if devpodName == "" {
		devpodName = ap.Pod // pre-owner-scoped fallback
	}
	clientIP := conn.RemoteAddr().String()
	fp := srvConn.Permissions.Extensions["devpod.io/pubkey-fp"]
	start := time.Now()
	sessionID := audit.NewSessionID(start)
	gateway.SessionOpen(slog.Default(), sessionID, ap, clientIP, fp)
	hooks, auditSess := ad.startSession(parent, audit.SessionMeta{
		ID: sessionID, User: ap.User, DevPod: devpodName, ClientIP: clientIP, PubkeyFP: fp, Pubkey: srvConn.Permissions.Extensions["devpod.io/pubkey"],
		AuthKind: ap.Kind, ProxyAlias: ap.Alias, OpenedAt: start,
		DevPodUID: srvConn.Permissions.Extensions["devpod.io/uid"], Owner: srvConn.Permissions.Extensions["devpod.io/owner"],
		Cluster: srvConn.Permissions.Extensions["devpod.io/cluster"], Gateway: ad.gatewayName,
		Node: srvConn.Permissions.Extensions["devpod.io/node"],
	})

	stats := &gateway.ProxyStats{}
	if auditSess != nil { // its row says its bytes so far while it is open
		auditSess.SetBytes(func() (int64, int64) { return stats.BytesClientToBackend.Load(), stats.BytesBackendToClient.Load() })
	}
	sessionResult := "ok"
	closeReason := "client_disconnect"

	defer func() {
		dur := time.Since(start)
		gateway.SessionClose(slog.Default(), sessionID, dur,
			stats.BytesClientToBackend.Load(), stats.BytesBackendToClient.Load(), closeReason)
		gateway.SessionsTotal.WithLabelValues(ap.User, ap.Pod, ap.Kind, sessionResult).Inc()
		gateway.SessionDurationSeconds.WithLabelValues(ap.User, ap.Pod, ap.Kind).Observe(dur.Seconds())
		recorder.SessionDisconnected(parent, devpodName, ap.User, closeReason)
		hooks.Close(closeReason, stats.BytesClientToBackend.Load(), stats.BytesBackendToClient.Load())
	}()

	endpoint := srvConn.Permissions.Extensions["devpod.io/endpoint"]
	dctx, dcancel := context.WithTimeout(parent, gateway.DialTimeout)
	cliConn, cliChans, cliReqs, err := dialer.DialIn(dctx, gateway.Target{
		Cluster: srvConn.Permissions.Extensions["devpod.io/cluster"], Addr: endpoint,
		DevPodUID: srvConn.Permissions.Extensions["devpod.io/uid"], User: ap.User,
	})
	dcancel()
	if err != nil {
		slog.Warn("dial_failed", "id", id, "endpoint", endpoint, "err", err)
		gateway.DialFailuresTotal.WithLabelValues(ap.Pod, classifyDialErr(err)).Inc()
		recorder.DialFailed(parent, devpodName, endpoint, err.Error())
		sessionResult = "error"
		closeReason = "dial_failed"
		return
	}
	defer cliConn.Close()
	if auditSess != nil {
		auditSess.SetBackendAddr(cliConn.LocalAddr().String())
	}

	recorder.SessionConnected(parent, devpodName, ap.User, clientIP, ap.Kind)
	// open until it ends, for the console's 集群 page
	defer gateway.OpenSessions.Add(gwlink.Session{
		ID: sessionID, User: ap.User, DevPod: devpodName, Cluster: srvConn.Permissions.Extensions["devpod.io/cluster"],
		Client: clientIP, Kind: ap.Kind, PubkeyFP: fp, Since: start,
	}, stats)()
	slog.Info("proxy_start", "id", id)
	if err := gateway.Proxy(srvConn, srvChans, srvReqs, cliConn, cliChans, cliReqs, stats, hooks); err != nil {
		slog.Info("proxy_end", "id", id, "err", err)
		// "disconnected by user" (SSH_DISCONNECT_BY_APPLICATION, reason 11)
		// is the normal way an OpenSSH client closes; not a proxy error.
		if isCleanDisconnect(err) {
			closeReason = "client_disconnect"
		} else {
			sessionResult = "error"
			closeReason = "proxy_error"
		}
	} else {
		slog.Info("proxy_end", "id", id)
	}
	// torn down by the recorder (an admin's 断开会话, fail-closed storage):
	// that, not the resulting transport error, is why the session ended
	if auditSess != nil && auditSess.KillReason() != "" {
		sessionResult = "killed"
		closeReason = auditSess.KillReason()
	}
}

// isCleanDisconnect returns true when err looks like a normal SSH
// SSH_MSG_DISCONNECT initiated by the peer (typically the OpenSSH
// client hanging up after the last channel closes).
func isCleanDisconnect(err error) bool {
	if err == nil {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "disconnected by user") || strings.Contains(msg, "reason 11")
}

// classifyAuthErr maps an Authenticate error to a short reason string
// used as a Prometheus label and audit log field.
func classifyAuthErr(err error) string {
	switch {
	case errors.Is(err, gateway.ErrUserNotFound):
		return "user_not_found"
	case errors.Is(err, gateway.ErrPubkeyMismatch):
		return "key_mismatch"
	case errors.Is(err, gateway.ErrAccessDenied):
		return "access_denied"
	case errors.Is(err, gateway.ErrDevPodNotFound):
		return "devpod_not_found"
	case errors.Is(err, gateway.ErrDevPodNotReady):
		return "devpod_not_ready"
	case errors.Is(err, gateway.ErrLoginNameFormat):
		return "bad_login_format"
	default:
		return "other"
	}
}

// buildIdentitySources composes the ordered identity-source chain
// from the cluster's GatewayConfig.
//
//   - CRD source is always present and queried first.
//   - LDAP source is appended when gw.Spec.LDAP != nil. The bind
//     password and CA bundle live as files under ldapSecretDir; the
//     chart mounts the referenced Secrets there.
func buildIdentitySources(
	ctx context.Context,
	c client.Reader,
	gw *devpodv1alpha1.GatewayConfig,
	ldapSecretDir string,
) ([]gateway.IdentitySource, error) {
	srcs := []gateway.IdentitySource{gateway.NewCRDSource(c)}
	if gw.Spec.LDAP == nil {
		return srcs, nil
	}
	lc := gateway.LDAPConfig{
		URL:              gw.Spec.LDAP.URL,
		CAPath:           filepath.Join(ldapSecretDir, "ca.crt"),
		BindDN:           gw.Spec.LDAP.BindDN,
		BindPasswordPath: filepath.Join(ldapSecretDir, "password"),
		BaseDN:           gw.Spec.LDAP.BaseDN,
		UserFilter:       gw.Spec.LDAP.UserFilter,
		PubkeyAttribute:  gw.Spec.LDAP.PubkeyAttribute,
		RequestTimeout:   time.Duration(gw.Spec.LDAP.RequestTimeoutSeconds) * time.Second,
		CacheTTL:         time.Duration(gw.Spec.LDAP.CacheTTLSeconds) * time.Second,
		NegativeCacheTTL: time.Duration(gw.Spec.LDAP.NegativeCacheTTLSeconds) * time.Second,
		StaleGrace:       time.Duration(gw.Spec.LDAP.StaleGraceSeconds) * time.Second,
	}
	ldapSrc, err := gateway.NewLDAPSource(ctx, lc)
	if err != nil {
		return nil, fmt.Errorf("ldap source: %w", err)
	}
	return append(srcs, ldapSrc), nil
}

// classifyDialErr maps a Dialer error to a short reason string used as
// a Prometheus label.
func classifyDialErr(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "deadline exceeded") || strings.Contains(msg, "i/o timeout"):
		return "timeout"
	case strings.Contains(msg, "connection refused"):
		return "refused"
	default:
		return "other"
	}
}
