package main

import (
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"regexp"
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
	MaxFileSize   int64 // in bytes, 0 means no limit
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
	size, err := parseSize(os.Getenv("MAX_FILE_SIZE"))
	if err != nil {
		return cfg, fmt.Errorf("MAX_FILE_SIZE: %w", err)
	}
	cfg.MaxFileSize = size
	return cfg, nil
}

var sizePattern = regexp.MustCompile(`^(\d{1,6}(?:[.,]\d{1,3})?)\s*([KMGT])B?$`)

// parseSize reads sizes like "500 MB" or "2GB", in the same decimal units the
// pages show. Empty and 0 mean no limit. A bare number is refused, because
// nobody could tell whether it means bytes or megabytes.
func parseSize(raw string) (int64, error) {
	raw = strings.ToUpper(strings.TrimSpace(raw))
	if raw == "" || raw == "0" {
		return 0, nil
	}
	m := sizePattern.FindStringSubmatch(raw)
	if m == nil {
		return 0, fmt.Errorf("%q ist keine gültige Größe, richtig ist zum Beispiel 500MB oder 2GB", raw)
	}
	n, err := strconv.ParseFloat(strings.Replace(m[1], ",", ".", 1), 64)
	if err != nil {
		return 0, err
	}
	unit := map[string]float64{"K": 1e3, "M": 1e6, "G": 1e9, "T": 1e12}[m[2]]
	return int64(math.Round(n * unit)), nil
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
