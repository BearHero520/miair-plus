package main

import (
	"context"
	"flag"
	"fmt"
	"github.com/BearHero520/miair-plus/internal/config"
	"github.com/BearHero520/miair-plus/internal/server"
	"github.com/BearHero520/miair-plus/internal/xiaomi"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	if err := run(); err != nil {
		// Fatal errors must remain available when the web UI cannot start.
		fmt.Fprintln(os.Stderr, "MiAir Plus startup/exit error:", err)
		os.Exit(1)
	}
}
func listenManagement(addr string) (net.Listener, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("invalid listen address %q: %w", addr, err)
	}
	// Default empty host (e.g. ":18310") to IPv4-only so the management port
	// never listens on public IPv6 unless an IPv6 address is explicitly specified.
	if host == "" {
		return net.Listen("tcp4", net.JoinHostPort("0.0.0.0", port))
	}
	if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		return net.Listen("tcp6", addr)
	}
	return net.Listen("tcp4", addr)
}

func run() error {
	data := flag.String("data", "data", "private data directory")
	listen := flag.String("listen", "0.0.0.0:18310", "management listen address (IPv4-only by default)")
	gatewaySocket := flag.String("gateway-socket", "", "fnOS gateway Unix socket path")
	noDiscovery := flag.Bool("no-discovery", false, "disable multicast advertising for development")
	version := flag.Bool("version", false, "print version")
	flag.Parse()
	if *version {
		fmt.Println("MiAir Plus " + server.Version)
		return nil
	}
	var gatewayListener net.Listener
	if *gatewaySocket != "" {
		var err error
		gatewayListener, err = listenGateway(*gatewaySocket)
		if err != nil {
			return err
		}
		defer gatewayListener.Close()
	}
	store, err := config.Open(*data)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	client := xiaomi.New(store)
	manager := server.NewManager(ctx, store, client, *noDiscovery)
	api := server.NewAPI(ctx, store, manager, client)
	log.SetOutput(api)
	go manager.Run()
	go client.Maintain(ctx)
	httpListener, err := listenManagement(*listen)
	if err != nil {
		cancel()
		manager.Close()
		return err
	}
	defer httpListener.Close()
	httpServer := &http.Server{Addr: *listen, Handler: api.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768}
	done := make(chan error, 2)
	var gatewayServer *http.Server
	if gatewayListener != nil {
		gatewayServer = &http.Server{Handler: api.GatewayHandler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768}
		defer gatewayServer.Close()
		go func() { done <- gatewayServer.Serve(gatewayListener) }()
		log.Printf("fnOS gateway listening on %s", *gatewaySocket)
	}
	defer httpServer.Close()
	go func() {
		log.Printf("MiAir Plus %s · Go · %s", server.Version, httpListener.Addr().String())
		done <- httpServer.Serve(httpListener)
	}()
	select {
	case <-ctx.Done():
	case err = <-done:
		if err != http.ErrServerClosed {
			cancel()
			manager.Close()
			return err
		}
	}
	cancel()
	shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	_ = httpServer.Shutdown(shutdown)
	if gatewayServer != nil {
		_ = gatewayServer.Shutdown(shutdown)
	}
	manager.Close()
	return nil
}
