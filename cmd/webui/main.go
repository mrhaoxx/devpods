// Copyright 2026 The DevPod Authors.
//
// SPDX-License-Identifier: Apache-2.0

// Command devpod-webui serves the DevPod web UI: OIDC login,
// template-mediated DevPod self-service, quota enforcement, and the
// embedded SPA.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/discovery"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/yaml"

	devpodv1alpha1 "github.com/mrhaoxx/devpod/api/v1alpha1"
	"github.com/mrhaoxx/devpod/internal/gpures"
	"github.com/mrhaoxx/devpod/internal/webui"
)

var scheme = runtime.NewScheme()

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(devpodv1alpha1.AddToScheme(scheme))
}

func main() {
	var (
		listen           string
		dpDir            string
		issuerURL        string
		oidcIssuer       string
		oidcClientID     string
		oidcSecretFile   string
		oidcName         string
		oidcScopes       string
		clientID         string
		clientSecretFile string
		redirectURL      string
		userPrefix       string
		admins           string
		sessionKeyFile   string
		defaultQuotaFile string
		devpodNamespace  string
		koreMode         string
		tlsCert, tlsKey  string

		pubkeySelfService bool
		sshAdvertise      string
		clusterEnv        []string
		passwordAuth      bool
		ldapAuth          bool
		ldapSecretDir     string
		passwordMinLength int
		externalURL       string
		sshLoginSuffix    string
		exposeNodeLabels  string
	)
	flag.StringVar(&listen, "listen", ":8080", "HTTP listen address")
	flag.StringVar(&dpDir, "dp-dir", "/usr/share/devpod/dp", "where the dp program is, one <os>-<arch>/dp each, served at /dp/download/<os>/<arch> (empty: none)")
	flag.StringVar(&oidcIssuer, "oidc-issuer-url", "", "OIDC issuer URL: when set, the only browser sign-in (the other methods then only prove who owns an existing account)")
	flag.StringVar(&oidcClientID, "oidc-client-id", "", "OIDC client id (required with --oidc-issuer-url)")
	flag.StringVar(&oidcSecretFile, "oidc-client-secret-file", "", "file containing the OIDC client secret (required with --oidc-issuer-url)")
	flag.StringVar(&oidcName, "oidc-name", "OIDC", "what the OIDC provider is called in the console")
	flag.StringVar(&oidcScopes, "oidc-scopes", "profile", "comma-separated scopes asked of the OIDC provider besides openid")
	flag.StringVar(&issuerURL, "gitlab-issuer-url", "", "GitLab OIDC issuer URL (enables OAuth when set)")
	flag.StringVar(&clientID, "oauth-client-id", "", "OAuth application client id (required for OAuth)")
	flag.StringVar(&clientSecretFile, "oauth-client-secret-file", "", "file containing the OAuth client secret (required for OAuth)")
	flag.StringVar(&redirectURL, "redirect-url", "", "external callback URL, e.g. https://devpod.example.com/auth/callback (required for OAuth)")
	flag.StringVar(&userPrefix, "user-prefix", "", "prefix mapping GitLab usernames to DevPod users")
	flag.StringVar(&admins, "admins", "", "comma-separated usernames granted admin (in addition to User.spec.admin)")
	flag.StringVar(&sessionKeyFile, "session-key-file", "", "file containing the session HMAC key, >= 32 bytes (required)")
	flag.StringVar(&defaultQuotaFile, "default-quota-file", "", "YAML/JSON UserQuota applied to users without spec.quota")
	flag.StringVar(&devpodNamespace, "devpod-namespace", "devpods", "namespace where DevPod objects live")
	flag.StringVar(&koreMode, "kore", "auto", "Kore integration: auto|on|off")
	flag.StringVar(&tlsCert, "tls-cert", "", "optional TLS certificate (default: TLS at the Ingress)")
	flag.StringVar(&tlsKey, "tls-key", "", "optional TLS key")
	flag.BoolVar(&pubkeySelfService, "pubkey-self-service", true,
		"allow users to manage SSH pubkeys via the UI; disable when keys are managed externally (LDAP)")
	flag.StringVar(&sshAdvertise, "ssh-advertise", "",
		"gateway address shown in SSH command lines, host or host:port (e.g. devpod.example.com:2222)")
	flag.Func("cluster-env", "NAME=VALUE (repeatable): in a console of one cluster, a variable of the cluster's environment, given to every DevPod and job rank that does not decline it; a console of several keeps each cluster's with its Cluster object", func(v string) error {
		clusterEnv = append(clusterEnv, v)
		return nil
	})
	flag.StringVar(&sshLoginSuffix, "ssh-login-suffix", "",
		"appended to the SSH login as <owner>+<pod>+<suffix> (e.g. a proxy/routing token)")
	flag.StringVar(&exposeNodeLabels, "expose-node-labels", "",
		"comma-separated node labels shown in the node views besides the built-in ones: a key, or a prefix ending in * (* alone: every label)")
	flag.BoolVar(&passwordAuth, "password-auth", false,
		"enable built-in username+password login (independent of OAuth)")
	flag.IntVar(&passwordMinLength, "password-min-length", 8, "minimum password length for create/reset/change")
	flag.BoolVar(&ldapAuth, "ldap-auth", false,
		"sign users in with their password in the LDAP directory of GatewayConfig.spec.ldap (the one the gateway takes SSH keys from)")
	flag.StringVar(&ldapSecretDir, "ldap-secret-dir", "/etc/devpod/webui/ldap",
		"directory holding the LDAP CA bundle ('ca.crt') and bind password ('password'); used with --ldap-auth")
	flag.StringVar(&externalURL, "external-url", "",
		"external base URL of the UI (https → Secure cookies + Origin check); defaults to the OAuth redirect's origin")
	af := addAuditFlags(flag.CommandLine)
	tf := addTelemetryFlags(flag.CommandLine)
	hf := addHTTPProxyFlags(flag.CommandLine)
	cf := addCLIFlags(flag.CommandLine)
	snf := addSnapshotFlags(flag.CommandLine)
	rf := addReservationFlags(flag.CommandLine)
	qf := addQueueFlags(flag.CommandLine)
	wf := addWebshellFlags(flag.CommandLine)
	clf := addClusterFlags(flag.CommandLine)
	gcName := flag.String("gateway-config-name", "default", "GatewayConfig holding the cluster default audit policy")
	gpuResources := flag.String("gpu-resources", "", "the extended resources that are GPUs, the default kind first: resource=Label,… (default: nvidia.com/gpu=NVIDIA, mthreads.com/gpu=Moore Threads, metax-tech.com/gpu=MetaX)")
	flag.Parse()
	if err := gpures.Set(*gpuResources); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	// OAuth is enabled when its issuer URL is set; password auth is an
	// independent switch. At least one must be on.
	oauthEnabled := issuerURL != ""
	if !oauthEnabled && !passwordAuth && !ldapAuth && oidcIssuer == "" {
		fatal(fmt.Errorf("no login method enabled: set --password-auth, --ldap-auth, --gitlab-issuer-url or --oidc-issuer-url"))
	}
	if sessionKeyFile == "" {
		fatal(fmt.Errorf("--session-key-file is required"))
	}
	if oauthEnabled {
		for name, v := range map[string]string{
			"--oauth-client-id": clientID, "--oauth-client-secret-file": clientSecretFile,
			"--redirect-url": redirectURL,
		} {
			if v == "" {
				fatal(fmt.Errorf("%s is required when OAuth is enabled", name))
			}
		}
	}

	sessionKey, err := os.ReadFile(sessionKeyFile)
	if err != nil || len(sessionKey) < 32 {
		fatal(fmt.Errorf("session key: need >= 32 bytes from %s (err=%v)", sessionKeyFile, err))
	}
	var clientSecret []byte
	if oauthEnabled {
		clientSecret, err = os.ReadFile(clientSecretFile)
		if err != nil {
			fatal(fmt.Errorf("client secret: %w", err))
		}
	}

	defaultQuota := devpodv1alpha1.UserQuota{}
	if defaultQuotaFile != "" {
		raw, err := os.ReadFile(defaultQuotaFile)
		if err != nil {
			fatal(fmt.Errorf("default quota: %w", err))
		}
		if err := yaml.UnmarshalStrict(raw, &defaultQuota); err != nil {
			fatal(fmt.Errorf("default quota: %w", err))
		}
	}

	restCfg := ctrl.GetConfigOrDie()

	koreEnabled := false
	switch koreMode {
	case "on":
		koreEnabled = true
	case "off":
	case "auto":
		dc, err := discovery.NewDiscoveryClientForConfig(restCfg)
		if err == nil {
			if _, err := dc.ServerResourcesForGroupVersion("kore.zjusct.io/v1alpha1"); err == nil {
				koreEnabled = true
			}
		}
	default:
		fatal(fmt.Errorf("--kore must be auto|on|off, got %q", koreMode))
	}
	slog.Info("kore integration", "enabled", koreEnabled, "mode", koreMode)

	mgr, err := ctrl.NewManager(restCfg, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: "0"},
		HealthProbeBindAddress: "0",
		Cache: cache.Options{
			ByObject: map[client.Object]cache.ByObject{
				&devpodv1alpha1.DevPod{}: {Namespaces: map[string]cache.Config{devpodNamespace: {}}},
				&corev1.Pod{}:            {Namespaces: map[string]cache.Config{devpodNamespace: {}}},
				&corev1.Event{}:          {Namespaces: map[string]cache.Config{devpodNamespace: {}}},
			},
		},
	})
	if err != nil {
		fatal(err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	if err := webui.RegisterIndexes(ctx, mgr.GetFieldIndexer()); err != nil {
		fatal(err)
	}
	defer stop()

	clusterEnvVars, err := webui.ParseClusterEnv(clusterEnv)
	if err != nil {
		fatal(err)
	}
	sshHost, sshPort := sshAdvertise, 22
	if h, p, err := net.SplitHostPort(sshAdvertise); err == nil {
		sshHost = h
		if n, perr := strconv.Atoi(p); perr == nil {
			sshPort = n
		}
	}

	// Cookie Secure + CSRF Origin derive from the external URL (falls
	// back to the OAuth redirect's origin).
	origin := originOf(externalURL)
	if origin == "" {
		origin = originOf(redirectURL)
	}
	adminSet := webui.AdminSet(splitNonEmpty(admins), userPrefix)

	sm := webui.NewSessionManager(sessionKey, 24*time.Hour)
	srv := &webui.Server{
		DPDir:        dpDir,
		Client:       mgr.GetClient(),
		Reader:       mgr.GetAPIReader(),
		LocalConfig:  restCfg,
		Cache:        mgr.GetCache(),
		NS:           devpodNamespace,
		Sessions:     sm,
		DefaultQuota: defaultQuota,
		KoreEnabled:  koreEnabled,
		Origin:       origin,

		PubkeySelfService: pubkeySelfService,
		SSHHost:           sshHost,
		ClusterEnv:        clusterEnvVars,
		SSHPort:           sshPort,
		SSHLoginSuffix:    sshLoginSuffix,
		ExposeNodeLabels:  splitNonEmpty(exposeNodeLabels),

		PasswordAuth:      passwordAuth,
		PasswordMinLength: passwordMinLength,
		Admins:            adminSet,
		SecureCookies:     strings.HasPrefix(origin, "https://"),
	}
	auditDeps, err := af.deps(ctx)
	if err != nil {
		fatal(err)
	}
	srv.Audit = auditDeps
	if auditDeps != nil {
		if srv.LiveSessions, err = af.liveSessions(mgr.GetAPIReader()); err != nil {
			fatal(err)
		}
	}
	srv.GatewayConfigName = *gcName
	if ldapAuth {
		if srv.LDAPAuth, err = ldapLogin(mgr.GetAPIReader(), *gcName, ldapSecretDir); err != nil {
			fatal(fmt.Errorf("--ldap-auth: %w", err))
		}
	}
	if srv.Reservations, err = rf.build(); err != nil {
		slog.Error("reservations", "err", err)
		os.Exit(1)
	}
	if srv.Queue, err = qf.build(); err != nil {
		slog.Error("queue", "err", err)
		os.Exit(1)
	}
	if srv.Queue != nil {
		// the registry is made below: asked for when a log is read
		srv.PodLogs = podLogs(restCfg, srv.ClusterRegistry)
		srv.PodAttach = podAttach(restCfg, srv.ClusterRegistry)
	}
	if srv.Snapshots, err = snf.build(restCfg); err != nil {
		slog.Error("snapshots", "err", err)
		os.Exit(1)
	}
	srv.CLIUser = cf.user
	if srv.CLIKey, err = cf.key(); err != nil {
		slog.Error("cli key", "err", err)
		os.Exit(1)
	}
	if srv.HTTPProxy, err = hf.build(); err != nil {
		slog.Error("http proxy", "err", err)
		os.Exit(1)
	}
	if srv.Webshell, err = wf.build(); err != nil {
		fatal(err)
	}
	if srv.Clusters, err = clf.build(ctx, mgr.GetClient(), mgr.GetAPIReader(), scheme, devpodNamespace); err != nil {
		fatal(err)
	}
	if srv.GatewayLinks, err = clf.gatewayLinks(ctx, mgr.GetAPIReader()); err != nil {
		fatal(err)
	}
	// the CLI run in the console: for the gateways of several clusters,
	// which hand it over — and for dp, a DevPod's own command line (it
	// comes with the telemetry's credential), in a console of one cluster too
	if srv.Clusters != nil || tf.enabled() {
		if srv.CLI, srv.CLILoopbackKey, err = consoleCLI(listen); err != nil {
			fatal(err)
		}
	}
	if srv.GatewayLinks != nil && srv.LiveSessions != nil {
		srv.LiveSessions.Via(srv.GatewayLinks) // a gateway that is elsewhere is reached over its own connection
	}

	waitTelemetry := func() {}
	if tf.enabled() {
		if waitTelemetry, err = tf.startTelemetry(ctx, restCfg, mgr, srv); err != nil {
			fatal(err)
		}
	}
	go func() {
		if err := mgr.Start(ctx); err != nil {
			fatal(err)
		}
	}()
	if !mgr.GetCache().WaitForCacheSync(ctx) {
		fatal(fmt.Errorf("cache sync failed"))
	}
	// reservations are carried out, and the queue scheduled, by the
	// console, on one replica at a time (a lease of their own: telemetry's
	// may be off)
	var leads func() bool // nil: every replica (no lease to share)
	if srv.Reservations != nil || srv.Queue != nil {
		el, err := tf.newElector(restCfg)
		if err != nil {
			fatal(err)
		}
		el.Name = "devpod-webui-reservations"
		go el.Run(ctx, func(context.Context) {}, func() {})
		leads = el.IsLeader
		if srv.Reservations != nil {
			go srv.RunReservations(ctx, el.IsLeader)
		}
		if srv.Queue != nil {
			go srv.RunQueue(ctx, el.IsLeader)
		}
	}
	// with the queue off, the pins its placement gave are swept on their own
	go srv.RunPinSweep(ctx, leads)

	if oauthEnabled {
		oauth, err := webui.NewOAuth(ctx, webui.OAuthConfig{
			IssuerURL:    issuerURL,
			ClientID:     clientID,
			ClientSecret: strings.TrimSpace(string(clientSecret)),
			RedirectURL:  redirectURL,
			UserPrefix:   userPrefix,
			Admins:       splitNonEmpty(admins),
		}, mgr.GetClient(), sm)
		if err != nil {
			fatal(err)
		}
		srv.OAuth = oauth
	}
	if oidcIssuer != "" {
		if oidcClientID == "" || oidcSecretFile == "" || externalURL == "" {
			fatal(fmt.Errorf("--oidc-issuer-url requires --oidc-client-id, --oidc-client-secret-file and --external-url"))
		}
		secret, err := os.ReadFile(oidcSecretFile)
		if err != nil || strings.TrimSpace(string(secret)) == "" {
			fatal(fmt.Errorf("cannot read a non-empty OIDC client secret from %s", oidcSecretFile))
		}
		srv.OIDC, err = webui.NewOIDC(ctx, webui.OIDCConfig{
			Name:         oidcName,
			IssuerURL:    oidcIssuer,
			ClientID:     oidcClientID,
			ClientSecret: strings.TrimSpace(string(secret)),
			RedirectURL:  strings.TrimRight(externalURL, "/") + "/auth/oidc/callback",
			Scopes:       strings.Split(oidcScopes, ","),
		})
		if err != nil {
			fatal(err)
		}
	}
	slog.Info("auth methods", "oidc", srv.OIDC != nil, "password", passwordAuth, "ldap", ldapAuth, "oauth", oauthEnabled, "secureCookies", srv.SecureCookies)

	httpSrv := &http.Server{Addr: listen, Handler: srv.Routes(), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	slog.Info("devpod-webui listening", "addr", listen)
	if tlsCert != "" {
		err = httpSrv.ListenAndServeTLS(tlsCert, tlsKey)
	} else {
		err = httpSrv.ListenAndServe()
	}
	if err != nil && err != http.ErrServerClosed {
		fatal(err)
	}
	// Shutdown: let the telemetry leader release its lease first, so the
	// next replica takes over at once instead of after the lease expires.
	waitTelemetry()
}

// originOf reduces the redirect URL to its scheme://host origin for
// the CSRF Origin check.
func originOf(redirectURL string) string {
	if i := strings.Index(redirectURL, "://"); i > 0 {
		rest := redirectURL[i+3:]
		if j := strings.Index(rest, "/"); j > 0 {
			return redirectURL[:i+3] + rest[:j]
		}
	}
	return redirectURL
}

func splitNonEmpty(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func fatal(err error) {
	slog.Error("fatal", "err", err)
	os.Exit(1)
}
