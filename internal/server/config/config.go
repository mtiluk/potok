package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/joho/godotenv"
)

type Config struct {
	Addr        string
	DataDir     string
	DatabaseURL string
	// AllowRegistration lets anyone with network access create an account
	// (ALLOW_REGISTRATION=true). Off by default: the first account becomes the
	// admin, and after that only an admin can create accounts.
	AllowRegistration bool
}

func LoadConfig() (Config, error) {
	if err := godotenv.Load(); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Config{}, err
	}

	cfg := Config{
		Addr:        os.Getenv("ADDR"),
		DataDir:     os.Getenv("DATA_DIR"),
		DatabaseURL: os.Getenv("DATABASE_URL"),
	}

	if v := os.Getenv("ALLOW_REGISTRATION"); v != "" {
		allow, err := strconv.ParseBool(v)
		if err != nil {
			return Config{}, fmt.Errorf("ALLOW_REGISTRATION must be true or false, got %q", v)
		}
		cfg.AllowRegistration = allow
	}

	if err := cfg.ValidateConfig(); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

func (cfg Config) ValidateConfig() error {
	if cfg.Addr == "" {
		return errors.New("ADDR is required")
	}
	if cfg.DataDir == "" {
		return errors.New("DATA_DIR is required")
	}
	if cfg.DatabaseURL == "" {
		return errors.New("DATABASE_URL is required")
	}
	return nil
}
