// Command mqttfryer bridges compatible Philips Airfryers to MQTT and serves
// an authenticated configuration and status interface. It also provides CLI
// flags for printing the build version and generating bcrypt password hashes.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
	"github.com/Steve-N-com/MQTTFryer/internal/mqtt"
	"github.com/Steve-N-com/MQTTFryer/internal/web"
	"golang.org/x/crypto/bcrypt"
)

// version is set at link time for published builds.
var version = "dev"

// main owns the application lifecycle. It loads the private configuration,
// starts the web server and bridge, restarts workers on operator revisions,
// and joins workers before shutting down the listener.
func main() {
	showVersion := flag.Bool("version", false, "print application version")
	dir := flag.String("config", "/config", "mountable configuration directory")
	hashPassword := flag.Bool("hash-password", false, "read password from standard input and print bcrypt hash")
	flag.Parse()
	if *showVersion {
		fmt.Println("MQTTFryer " + version)
		return
	}
	if *hashPassword {
		p, e := bufio.NewReader(os.Stdin).ReadString('\n')
		if e != nil && p == "" {
			os.Exit(1)
		}
		p = strings.TrimSuffix(strings.TrimSuffix(p, "\n"), "\r")
		if len(p) < 12 || len(p) > 72 {
			fmt.Fprintln(os.Stderr, "password must be 12–72 bytes")
			os.Exit(1)
		}
		h, e := bcrypt.GenerateFromPassword([]byte(p), bcrypt.DefaultCost)
		if e != nil {
			os.Exit(1)
		}
		fmt.Println(string(h))
		return
	}
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	logger.Info("MQTTFryer " + version + " starting")
	store, err := config.Open(*dir)
	if err != nil {
		logger.Error("configuration could not be loaded")
		os.Exit(1)
	}
	cfg, revision := store.RuntimeConfig()
	logger.Info("configuration loaded", "writable", store.Writable(), "devices", len(cfg.Devices), "web_listen", cfg.Web.Listen, "web_locked", cfg.Web.PasswordHash == "")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	monitor := &mqtt.Monitor{}
	srv := &http.Server{Addr: cfg.Web.Listen, Handler: &web.Server{Store: store, Monitor: monitor, Version: version}, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 90 * time.Second}
	done := make(chan error, 1)
	go func() {
		logger.Info("web listener starting", "address", srv.Addr)
		done <- srv.ListenAndServe()
	}()
	var cancel context.CancelFunc
	var finished chan struct{}
	start := func(c config.Config) {
		workerCtx, stop := context.WithCancel(ctx)
		cancel = stop
		finished = make(chan struct{})
		go func() { defer close(finished); mqtt.Run(workerCtx, c, monitor, store) }()
	}
	start(cfg)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
loop:
	for {
		select {
		case <-ctx.Done():
			logger.Info("shutdown requested")
			break loop
		case err := <-done:
			if err != http.ErrServerClosed {
				logger.Error("web listener failed")
			}
			break loop
		case <-ticker.C:
			next, nextRevision := store.RuntimeConfig()
			mqttChanged := next.MQTT != cfg.MQTT
			devicesChanged := nextRevision != revision
			if next.Web.Listen != cfg.Web.Listen {
				logger.Warn("web listener change requires restart")
			}
			if mqttChanged || devicesChanged {
				logger.Info("reloading MQTT and device configuration", "mqtt_changed", mqttChanged, "devices_changed", devicesChanged)
				cancel()
				<-finished
				// A worker may have persisted a rotated token while shutting down.
				next, nextRevision = store.RuntimeConfig()
				start(next)
				logger.Info("MQTT and device configuration reloaded")
			}
			cfg = next
			revision = nextRevision
		}
	}
	logger.Info("MQTTFryer shutting down")
	cancel()
	<-finished
	shutdownCtx, stopShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Warn("web graceful shutdown timed out or failed")
		_ = srv.Close()
	}
	logger.Info("MQTTFryer stopped")
}
