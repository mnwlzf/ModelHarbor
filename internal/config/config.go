package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

type Config struct {
	Address    string
	DataDir    string
	AdminToken string
	NapCatURL string
	NapCatToken string
}

func Load() (Config, error) {
	c := Config{Address: value("MODELHARBOR_ADDRESS", "127.0.0.1:18080"), DataDir: value("MODELHARBOR_DATA_DIR", "./data"), AdminToken: os.Getenv("MODELHARBOR_ADMIN_TOKEN"), NapCatURL: os.Getenv("MODELHARBOR_NAPCAT_URL"), NapCatToken: os.Getenv("MODELHARBOR_NAPCAT_TOKEN")}
	if _, _, err := net.SplitHostPort(c.Address); err != nil {
		return c, fmt.Errorf("MODELHARBOR_ADDRESS must be host:port: %w", err)
	}
	var err error
	c.DataDir, err = filepath.Abs(c.DataDir)
	if err != nil {
		return c, err
	}
	if strings.TrimSpace(c.AdminToken) != "" && len(c.AdminToken) < 24 {
		return c, fmt.Errorf("MODELHARBOR_ADMIN_TOKEN must contain at least 24 characters")
	}
	return c, nil
}

func value(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
