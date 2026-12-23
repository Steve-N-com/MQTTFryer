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
	"reflect"
	"strings"
	"syscall"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
	"github.com/Steve-N-com/MQTTFryer/internal/mqtt"
	"github.com/Steve-N-com/MQTTFryer/internal/web"
	"golang.org/x/crypto/bcrypt"
)

func main() {
	dir := flag.String("config", "/config", "mountable configuration directory")
	hashPassword := flag.Bool("hash-password", false, "read password from standard input and print bcrypt hash")
	flag.Parse()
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
	store, err := config.Open(*dir)
	if err != nil {
		logger.Error("configuration could not be loaded")
		os.Exit(1)
	}
	cfg := store.Get()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	monitor := &mqtt.Monitor{}
	srv := &http.Server{Addr: cfg.Web.Listen, Handler: &web.Server{Store: store, Monitor: monitor}, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 20 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	var cancel context.CancelFunc
	var finished chan struct{}
	start := func(c config.Config) {
		workerCtx, stop := context.WithCancel(ctx)
		cancel = stop
		finished = make(chan struct{})
		go func() { defer close(finished); mqtt.Run(workerCtx, c, monitor) }()
	}
	start(cfg)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case err := <-done:
			if err != http.ErrServerClosed {
				logger.Error("web listener failed")
			}
			break loop
		case <-ticker.C:
			next := store.Get()
			if !reflect.DeepEqual(next.MQTT, cfg.MQTT) || !reflect.DeepEqual(next.Devices, cfg.Devices) {
				cancel()
				<-finished
				start(next)
				logger.Info("MQTT and device configuration reloaded")
			}
			cfg = next
		}
	}
	cancel()
	<-finished
	shutdownCtx, stopShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopShutdown()
	_ = srv.Shutdown(shutdownCtx)
}
