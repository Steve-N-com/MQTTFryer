package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Steve-N-com/MQTTFryer/internal/config"
	"github.com/Steve-N-com/MQTTFryer/internal/mqtt"
	"github.com/Steve-N-com/MQTTFryer/internal/web"
)

func main() {
	dir := flag.String("config", "/config", "mountable configuration directory")
	flag.Parse()
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	store, err := config.Open(*dir)
	if err != nil {
		logger.Error("configuration error", "error", err)
		os.Exit(1)
	}
	cfg := store.Get()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	srv := &http.Server{Addr: cfg.Web.Listen, Handler: &web.Server{Store: store}, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		logger.Info("web interface starting", "address", cfg.Web.Listen)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("web listener error", "error", err)
		}
	}()
	// Do not simulate device status: until a compatible protocol adapter exists, report unavailable.
	var broker *mqtt.Client
	broker, err = mqtt.New(cfg.MQTT)
	if err != nil {
		logger.Warn("MQTT unavailable", "error", err)
	} else {
		for _, d := range cfg.Devices {
			_ = broker.Publish(d.Location+"/"+d.Name+"/available", "offline")
		}
		logger.Info("MQTT connected")
	}
	<-ctx.Done()
	if broker != nil {
		broker.Close()
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}
