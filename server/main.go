package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"video-agent-platform/server/internal/platform"
)

func main() {
	if err := run(); err != nil {
		slog.Error("后端退出", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	config := platform.ConfigFromEnv()
	startup, cancel := context.WithTimeout(ctx, 30*time.Second)
	app, err := platform.Open(startup, config)
	cancel()
	if err != nil {
		return err
	}
	defer app.Close()

	// 停止接收 HTTP 请求后再关闭队列和数据库，让已受理的请求有机会完成。
	server := &http.Server{Addr: config.Addr, Handler: app.Handler(), ReadHeaderTimeout: 10 * time.Second}
	httpErr := make(chan error, 1)
	go func() { httpErr <- server.ListenAndServe() }()
	slog.Info("视频分析 API 已启动", "address", config.Addr)
	select {
	case err := <-httpErr:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		err := server.Shutdown(shutdown)
		if err != nil {
			_ = server.Close()
		}
		return err
	}
}
