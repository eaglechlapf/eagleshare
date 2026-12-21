package main

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"
)

const minAdminPassword = 12

type config struct {
	Listen        string
	UploadDir     string
	ConfigDir     string
	AdminPassword string
	BaseURL       string // public address for links; empty means "as opened in the browser"
	TrustProxy    bool
}

func loadConfig() (config, error) {
	cfg := config{
		Listen:        ":28200",
		UploadDir:     envOr("UPLOAD_DIR", "/data"),
		ConfigDir:     envOr("CONFIG_DIR", "/config"),
		AdminPassword: os.Getenv("ADMIN_PASSWORD"),
	}
	if file := os.Getenv("ADMIN_PASSWORD_FILE"); file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return cfg, fmt.Errorf("ADMIN_PASSWORD_FILE: %w", err)
		}
		cfg.AdminPassword = strings.TrimRight(string(b), "\r\n")
	}
	if utf8.RuneCountInString(cfg.AdminPassword) < minAdminPassword {
		return cfg, fmt.Errorf("ADMIN_PASSWORD muss mindestens %d Zeichen lang sein", minAdminPassword)
	}
	if raw := strings.TrimRight(os.Getenv("BASE_URL"), "/"); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.User != nil {
			return cfg, errors.New("BASE_URL muss so aussehen: https://dateien.example.com")
		}
		cfg.BaseURL = raw
	}
	if raw := os.Getenv("TRUST_PROXY"); raw != "" {
		v, err := strconv.ParseBool(raw)
		if err != nil {
			return cfg, errors.New("TRUST_PROXY muss true oder false sein")
		}
		cfg.TrustProxy = v
	}
	return cfg, nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) (int, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return fallback, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("%s muss eine Zahl sein", key)
	}
	return v, nil
}
