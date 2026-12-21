// EagleShare is a small self-hosted file sharing service: one admin uploads
// files in the browser and hands out links for others to download them.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
	_ "time/tzdata" // the image has no zoneinfo files, but TZ must work
)

func main() {
	log.SetFlags(log.LstdFlags)
	command := "serve"
	if len(os.Args) > 1 {
		command = os.Args[1]
	}
	var err error
	switch command {
	case "serve":
		err = serve()
	case "init":
		err = initVolumes()
	case "healthcheck":
		err = healthcheck()
	default:
		err = fmt.Errorf("unbekannter Befehl %q (erlaubt: serve, init, healthcheck)", command)
	}
	if err != nil {
		log.Fatalf("FEHLER: %v", err)
	}
}

func serve() error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	for _, dir := range []string{cfg.UploadDir, cfg.ConfigDir} {
		if err := checkWritable(dir); err != nil {
			return err
		}
	}
	store, err := openStore(filepath.Join(cfg.ConfigDir, "eagleshare.json"))
	if err != nil {
		return err
	}
	app, err := newApp(cfg, store)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           app.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// Uploads and downloads extend these two for as long as data flows.
		ReadTimeout:    time.Minute,
		WriteTimeout:   time.Minute,
		IdleTimeout:    30 * time.Second,
		MaxHeaderBytes: 32 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go app.cleanupLoop(ctx)
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if srv.Shutdown(shutdownCtx) != nil {
			srv.Close()
		}
	}()
	log.Printf("EagleShare läuft auf %s, Dateien liegen in %s", cfg.Listen, cfg.UploadDir)
	if err := srv.Serve(limitListener(listener, maxConnections, maxPerClient)); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-stopped // running downloads get a moment to finish
	app.flushDownloads()
	return nil
}

func checkWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".eagleshare-test-*")
	if err != nil {
		return fmt.Errorf("in %s kann nicht geschrieben werden (Benutzer %d:%d). "+
			"Unter Linux muss der Ordner auf dem Host diesem Benutzer gehören, oder PUID und PGID in der .env "+
			"müssen zum Besitzer des Ordners passen: %w", dir, os.Getuid(), os.Getgid(), err)
	}
	f.Close()
	return os.Remove(f.Name())
}

// initVolumes runs once as root, without network, before the service starts.
// It hands folders that Docker has just created over to the unprivileged user.
// A folder that already has content is never touched, except our own config.
func initVolumes() error {
	uid, err := envInt("PUID", 1000)
	if err != nil {
		return err
	}
	gid, err := envInt("PGID", 1000)
	if err != nil {
		return err
	}
	if uid == 0 || gid == 0 {
		return errors.New("PUID und PGID dürfen nicht 0 (root) sein")
	}
	uploads, config := envOr("UPLOAD_DIR", "/data"), envOr("CONFIG_DIR", "/config")
	if err := os.Lchown(config, uid, gid); err != nil {
		return err
	}
	for _, name := range []string{"eagleshare.json"} {
		if err := os.Lchown(filepath.Join(config, name), uid, gid); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	entries, err := os.ReadDir(uploads)
	if err != nil {
		log.Printf("Upload-Ordner bleibt unverändert: %v", err)
		return nil
	}
	info, err := os.Stat(uploads)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if len(entries) > 0 || !ok || owner.Uid != 0 {
		return nil
	}
	if err := os.Lchown(uploads, uid, gid); err != nil {
		// Network drives and Windows folders may not support owners at all.
		log.Printf("Besitzer des Upload-Ordners nicht geändert: %v", err)
	}
	return nil
}

func healthcheck() error {
	client := http.Client{Timeout: 3 * time.Second}
	res, err := client.Get("http://127.0.0.1:28200/healthz")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Status %d", res.StatusCode)
	}
	return nil
}
