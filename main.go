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
		var usable bool
		if usable, err = initVolumes(); usable {
			log.Print("Setup successful. This container is done and stays stopped, EagleShare starts now.")
		}
	case "healthcheck":
		err = healthcheck()
	default:
		err = fmt.Errorf("unknown command %q (use serve, init or healthcheck)", command)
	}
	if err != nil {
		log.Fatalf("ERROR: %v", err)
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
		ConnState:      expectNextRequest,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	app.stopping = ctx.Done()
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
	log.Printf("EagleShare is running on %s, files are stored in %s", cfg.Listen, cfg.UploadDir)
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
		return fmt.Errorf("cannot write to %s as user %d:%d. "+
			"On Linux the folder on the host must belong to this user, or PUID and PGID "+
			"must match the owner of the folder: %w", dir, os.Getuid(), os.Getgid(), err)
	}
	f.Close()
	return os.Remove(f.Name())
}

// initVolumes runs once as root, without network, before the service starts.
// It hands folders that Docker has just created over to the unprivileged user.
// A folder that already has content is never touched, except our own config. It
// reports whether that user can write to the upload folder afterwards.
func initVolumes() (usable bool, err error) {
	uid, err := envInt("PUID", 1000)
	if err != nil {
		return false, err
	}
	gid, err := envInt("PGID", 1000)
	if err != nil {
		return false, err
	}
	if uid == 0 || gid == 0 {
		return false, errors.New("PUID and PGID must not be 0 (root)")
	}
	uploads, config := envOr("UPLOAD_DIR", "/data"), envOr("CONFIG_DIR", "/config")
	if err := os.Lchown(config, uid, gid); err != nil {
		return false, err
	}
	for _, name := range []string{"eagleshare.json"} {
		if err := os.Lchown(filepath.Join(config, name), uid, gid); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	info, err := os.Stat(uploads)
	if err != nil {
		return false, err
	}
	entries, err := os.ReadDir(uploads)
	owner, ok := info.Sys().(*syscall.Stat_t)
	switch {
	case err != nil:
		log.Printf("Upload folder left unchanged: %v", err)
	case len(entries) > 0 || !ok || owner.Uid != 0:
		log.Print("Upload folder is already in use, left unchanged")
	default:
		// Network drives and Windows folders may not support owners at all.
		if err := os.Lchown(uploads, uid, gid); err != nil {
			log.Printf("Owner of the upload folder not changed: %v", err)
		} else {
			log.Printf("New upload folder handed over to user %d:%d", uid, gid)
		}
	}
	if info, err = os.Stat(uploads); err != nil {
		return false, err
	}
	if owner, ok = info.Sys().(*syscall.Stat_t); ok && !mayWrite(info.Mode(), int(owner.Uid), int(owner.Gid), uid, gid) {
		log.Printf("WARNING: The upload folder belongs to user %d:%d, EagleShare runs as %d:%d and probably cannot write to it. "+
			"Change the owner of the folder on the host, or set PUID and PGID to its owner.", owner.Uid, owner.Gid, uid, gid)
		return false, nil
	}
	return true, nil
}

// mayWrite applies the classic Unix permissions of a folder.
func mayWrite(mode os.FileMode, owner, group, uid, gid int) bool {
	const writeAndEnter = 0o3
	switch {
	case owner == uid:
		mode >>= 6
	case group == gid:
		mode >>= 3
	}
	return mode&writeAndEnter == writeAndEnter
}

func healthcheck() error {
	client := http.Client{Timeout: 3 * time.Second}
	res, err := client.Get("http://127.0.0.1:28200/healthz")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	return nil
}
