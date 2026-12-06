package platform

import (
	"com.rasul/internal/monitoring"
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func Main() {
	if len(os.Args) > 1 && os.Args[1] == "mojaloop" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := runMojaloop(ctx, os.Args[2:], os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	agentConfig := flag.String("agent-config", "/etc/rasul-monitor.json", "private monitoring agent configuration")
	monitorVersion := flag.Bool("monitor-version", false, "print monitoring protocol version")
	mode := flag.String("mode", "control", "control or proxy")
	config := flag.String("config", "rasul.json", "application configuration")
	listen := flag.String("listen", ":8080", "listen address")
	state := flag.String("state", "routes.json", "route state file")
	endpoint := flag.String("control-url", "", "route snapshot URL (HTTPS)")
	autoTokens := flag.Bool("auto-tokens", false, "generate and persist missing control tokens")
	tokenFile := flag.String("token-file", "state/tokens.json", "private startup token file")
	flag.Parse()
	if *monitorVersion {
		fmt.Println("rasul-monitor-v1")
		return
	}
	if *mode == "agent" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := monitoring.RunAgent(ctx, *agentConfig); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *autoTokens && *mode == "control" {
		if err := ensureTokens(*tokenFile); err != nil {
			log.Fatalf("startup tokens: %v", err)
		}
		log.Printf("Control tokens loaded; persistent credentials: %s", *tokenFile)
	}
	c, e := LoadConfig(*config)
	if e != nil {
		if os.IsNotExist(e) {
			log.Fatalf("configuration %q missing: run make init-config or mount your configuration at that path, then edit manager and application settings", *config)
		}
		log.Fatal(e)
	}
	token := os.Getenv("RASUL_API_TOKEN")
	if len(token) < 32 {
		log.Fatal("RASUL_API_TOKEN must contain at least 32 characters")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var handler http.Handler
	switch *mode {
	case "control":
		applicationsPath := filepath.Join(filepath.Dir(*state), "applications.json")
		c, e = loadApplications(c, applicationsPath, *state)
		if e != nil {
			log.Fatal(e)
		}
		secret := os.Getenv("RASUL_WEBHOOK_TOKEN")
		if len(secret) < 32 {
			log.Fatal("RASUL_WEBHOOK_TOKEN must contain at least 32 characters")
		}
		store, e := OpenStore(*state, c)
		if e != nil {
			log.Fatal(e)
		}
		api := &API{ApplicationsPath: applicationsPath, Config: c, Store: store, Swarm: Swarm{Config: c, Runner: SSH{c}}, Token: token, WebhookToken: secret}
		if os.Getenv("RASUL_MOJALOOP_DEPLOY") == "true" {
			api.mojaloopDeploy.context = ctx
		}
		api.Connection, e = openConnection(c, filepath.Join(filepath.Dir(*state), "manager-connection.json"))
		if e != nil {
			log.Fatal(e)
		}
		api.Swarm.Runner = api.Connection
		api.Monitor, e = openMonitor(filepath.Join(filepath.Dir(*state), "monitoring.json"), os.Getenv("RASUL_MONITOR_URL"), os.Getenv("RASUL_MONITOR_IMAGE"))
		if e != nil {
			log.Fatal(e)
		}
		api.Workers, e = openWorkers(c, filepath.Join(filepath.Dir(*state), "worker-settings.json"))
		if e != nil {
			log.Fatal(e)
		}
		go api.Monitor.runSecurity(ctx)
		api.Dashboard, e = NewDashboard()
		if e != nil {
			log.Fatal(e)
		}
		log.Println("Dashboard login: root; password from RASUL_ROOT_PASSWORD or the configured password file")
		handler = api.Handler()
	case "proxy":
		if len(*endpoint) < 8 || (*endpoint)[:8] != "https://" {
			log.Fatal("control-url must use HTTPS")
		}
		router := NewRouter(c)
		client := &http.Client{Timeout: 5 * time.Second}
		if e := FetchRoutes(client, *endpoint, token, router); e != nil {
			log.Fatal(e)
		}
		handler = router
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if e := FetchRoutes(client, *endpoint, token, router); e != nil {
						log.Printf("route refresh failed; keeping last snapshot: %v", e)
					}
				}
			}
		}()
	default:
		log.Fatal("unknown mode")
	}
	server := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		server.Shutdown(shutdown)
	}()
	log.Printf("Rasul %s listening on %s", *mode, *listen)
	if e := server.ListenAndServe(); e != nil && e != http.ErrServerClosed {
		log.Fatal(e)
	}
}
