package cli

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/0xfelixli/reef/internal/admin"
	"github.com/0xfelixli/reef/internal/config"
	"github.com/0xfelixli/reef/internal/gateway"
	"github.com/0xfelixli/reef/internal/store"
)

func adminClientFor(cfg *config.Config) *admin.Client {
	return admin.NewClient(cfg.Server.AdminListen, config.ResolveSecret(cfg.Server.AdminToken))
}

func runServe(cfgPath string) error {
	if err := config.EnsureConfigDir(); err != nil {
		return err
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	if _, err := config.EnsureAccessTokens(cfg, cfgPath); err != nil {
		return err
	}
	st, err := store.Open(config.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()

	// Prune old records in background on startup
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = st.PruneOlderThan(ctx, cfg.Defaults.RetentionDays)
	}()

	gw := gateway.New(cfg, cfgPath, st)
	adm := admin.NewServer(gw)

	// Hot-reload config.yaml automatically when edited externally on disk
	watchStop := make(chan struct{})
	defer close(watchStop)
	go watchConfigFile(cfgPath, gw, watchStop)

	gwSrv := &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           gw.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	admSrv := &http.Server{
		Addr:              cfg.Server.AdminListen,
		Handler:           adm.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	_ = os.WriteFile(config.PIDPath(), []byte(strconv.Itoa(os.Getpid())), 0o644)
	defer os.Remove(config.PIDPath())

	errCh := make(chan error, 2)
	go func() {
		if err := gwSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("gateway server: %w", err)
		}
	}()
	go func() {
		if err := admSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- fmt.Errorf("admin server: %w", err)
		}
	}()

	fmt.Printf("🪸 reef gateway listening on http://%s (admin: http://%s)\n", cfg.Server.Listen, cfg.Server.AdminListen)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case err := <-errCh:
		return err
	case <-sigCh:
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = gwSrv.Shutdown(ctx)
		_ = admSrv.Shutdown(ctx)
		return nil
	}
}

func startDaemonDetached(cfgPath string) error {
	if err := config.EnsureConfigDir(); err != nil {
		return err
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	if _, err := config.EnsureAccessTokens(cfg, cfgPath); err != nil {
		return err
	}
	client := adminClientFor(cfg)
	if _, err := client.Status(context.Background()); err == nil {
		return nil // already running
	}

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logFile, err := os.OpenFile(config.LogPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	args := []string{"serve"}
	if cfgPath != "" {
		args = append(args, "--config", cfgPath)
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdin = nil
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return err
	}
	pid := cmd.Process.Pid
	_ = logFile.Close()
	_ = cmd.Process.Release()

	// Wait up to 4s for admin endpoint to come up
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		_, err := client.Status(ctx)
		cancel()
		if err == nil {
			return nil
		}
		time.Sleep(80 * time.Millisecond)
	}
	return fmt.Errorf("daemon started (pid %d) but did not respond on %s; check %s", pid, cfg.Server.AdminListen, config.LogPath())
}

func stopDaemon(cfgPath string) error {
	pid := 0
	if data, err := os.ReadFile(config.PIDPath()); err == nil {
		if parsed, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && parsed > 0 {
			pid = parsed
		}
	}
	// Fallback: ask live admin server for its PID in case pid file is missing or stale
	if pid == 0 {
		if cfg, err := config.Load(cfgPath); err == nil {
			client := adminClientFor(cfg)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			st, err := client.Status(ctx)
			cancel()
			if err == nil && st.PID > 0 {
				pid = st.PID
			}
		}
	}
	if pid == 0 {
		return fmt.Errorf("reef daemon is not running (no pid file)")
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	if err := proc.Signal(syscall.SIGTERM); err != nil {
		_ = os.Remove(config.PIDPath())
		return fmt.Errorf("signal pid %d: %w", pid, err)
	}
	// Wait up to 3s for process to exit and release ports
	exited := false
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := proc.Signal(syscall.Signal(0)); err != nil {
			exited = true
			break
		}
		time.Sleep(60 * time.Millisecond)
	}
	if !exited {
		_ = proc.Signal(syscall.SIGKILL)
		time.Sleep(100 * time.Millisecond)
	}
	_ = os.Remove(config.PIDPath())
	return nil
}

func watchConfigFile(path string, gw *gateway.Gateway, stop <-chan struct{}) {
	if path == "" {
		return
	}
	var lastMod time.Time
	var lastSize int64
	if fi, err := os.Stat(path); err == nil {
		lastMod = fi.ModTime()
		lastSize = fi.Size()
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			fi, err := os.Stat(path)
			if err != nil {
				continue
			}
			if !fi.ModTime().Equal(lastMod) || fi.Size() != lastSize {
				lastMod = fi.ModTime()
				lastSize = fi.Size()
				if next, err := config.Load(path); err == nil {
					_ = gw.UpdateConfig(next, false)
				}
			}
		}
	}
}
