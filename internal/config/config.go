// Package config resolves runtime settings from CLI flags, environment
// variables, and a .env file, in that order of precedence.
//
// The layering matches the rest of the lmorchard.com companion tools: CLI flags
// beat environment variables, which beat a .env file, which beats the built-in
// defaults. Each tier is applied only when it actually supplies a value, so a
// flag left empty never shadows an environment variable.
package config

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// ErrMissingHMACKey is returned when no blind-index key is configured. It is a
// distinct error because losing this key is data loss, not a misconfiguration to
// auto-repair: a service that silently generates one would mint a fresh key on
// every container rebuild and orphan every existing record.
var ErrMissingHMACKey = errors.New("OUTPOST_STORAGE_HMAC_KEY is required and has no default")

// Default values for settings that can safely have one.
const (
	DefaultAddr     = ":8080"
	DefaultDBPath   = "/data/outpost.db"
	DefaultOrigins  = "https://wishlist.lmorchard.com"
	DefaultRate     = "10/min"
	DefaultLogLevel = "info"
)

// Config is the resolved runtime configuration.
type Config struct {
	Addr      string
	DBPath    string
	HMACKey   []byte
	Origins   []string
	Rate      string
	LogLevel  string
	EnvFile   string
	// MetricsToken guards GET /metrics. Empty closes the endpoint.
	MetricsToken string

	verbosity int
}

// Flags carries values supplied on the command line. Zero values mean "not
// supplied" and are ignored, letting the next tier apply.
type Flags struct {
	Addr     string
	DBPath   string
	EnvFile  string
	LogLevel string
}

// Load builds a Config from the given flags, the process environment, and an
// optional .env file.
//
// The .env path itself is resolved before anything else: the flag wins, then
// OUTPOST_STORAGE_ENV_FILE, then a literal ".env" if it exists. A missing file
// is not an error, because most deployments configure through the environment.
func Load(flags Flags) (*Config, error) {
	envFile := flags.EnvFile
	if envFile == "" {
		envFile = os.Getenv("OUTPOST_STORAGE_ENV_FILE")
	}
	if envFile == "" {
		if _, err := os.Stat(".env"); err == nil {
			envFile = ".env"
		}
	}

	fileVals := map[string]string{}
	if envFile != "" {
		vals, err := parseEnvFile(envFile)
		if err != nil {
			return nil, err
		}
		fileVals = vals
	}

	// pick resolves one setting through the tiers. The empty-string checks are
	// deliberate: `--db ""` is a mistake, not an instruction to use an empty
	// path, so it falls through rather than overriding.
	pick := func(flagVal, envName, defaultVal string) string {
		if flagVal != "" {
			return flagVal
		}
		if v := os.Getenv(envName); v != "" {
			return v
		}
		if v := fileVals[envName]; v != "" {
			return v
		}
		return defaultVal
	}

	cfg := &Config{
		Addr:     pick(flags.Addr, "OUTPOST_STORAGE_ADDR", DefaultAddr),
		DBPath:   pick(flags.DBPath, "OUTPOST_STORAGE_DB", DefaultDBPath),
		Rate:     pick("", "OUTPOST_STORAGE_RATE", DefaultRate),
		LogLevel: pick(flags.LogLevel, "OUTPOST_STORAGE_LOG_LEVEL", DefaultLogLevel),
		EnvFile:  envFile,
		// Deliberately no default. An unset metrics token closes /metrics; it does
		// not open it. See internal/server/metrics.go for why source-address gating
		// could not work.
		MetricsToken: pick("", "OUTPOST_STORAGE_METRICS_TOKEN", ""),
	}

	origins := pick("", "OUTPOST_STORAGE_ORIGINS", DefaultOrigins)
	for _, o := range strings.Split(origins, ",") {
		if o = strings.TrimSpace(o); o != "" {
			cfg.Origins = append(cfg.Origins, o)
		}
	}

	// The HMAC key has no default and is read from every tier like anything else.
	rawKey := pick("", "OUTPOST_STORAGE_HMAC_KEY", "")
	if rawKey == "" {
		return nil, ErrMissingHMACKey
	}
	key, err := hex.DecodeString(strings.TrimSpace(rawKey))
	if err != nil {
		return nil, fmt.Errorf("OUTPOST_STORAGE_HMAC_KEY must be hex-encoded: %w", err)
	}
	if len(key) < 32 {
		return nil, fmt.Errorf("OUTPOST_STORAGE_HMAC_KEY must be at least 32 bytes (got %d)", len(key))
	}
	cfg.HMACKey = key

	return cfg, nil
}

// Validate checks settings that are structurally required regardless of source.
func (c *Config) Validate() error {
	if c.Addr == "" {
		return errors.New("listen address must not be empty")
	}
	if c.DBPath == "" {
		return errors.New("database path must not be empty")
	}
	return nil
}

// parseEnvFile reads KEY=value lines, ignoring comments and blank lines.
//
// Quoting is deliberately minimal: a value wrapped in matching single or double
// quotes has them stripped, and nothing else is interpreted. This matches the
// .env files used elsewhere in the stack and avoids inventing a shell dialect.
func parseEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("reading env file %s: %w", path, err)
	}
	defer f.Close()

	vals := map[string]string{}
	scanner := bufio.NewScanner(f)
	line := 0
	for scanner.Scan() {
		line++
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		text = strings.TrimPrefix(text, "export ")
		key, value, ok := strings.Cut(text, "=")
		if !ok {
			continue // tolerate stray lines rather than refusing to boot
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if len(value) >= 2 {
			if (value[0] == '"' && value[len(value)-1] == '"') ||
				(value[0] == '\'' && value[len(value)-1] == '\'') {
				value = value[1 : len(value)-1]
			}
		}
		vals[key] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading env file %s: %w", path, err)
	}
	return vals, nil
}

// ParseRate parses a "N/unit" rate such as "10/min". Unit may be sec, min, or
// hour. It returns the count and the window length in seconds.
func ParseRate(s string) (count int, windowSec int, err error) {
	countStr, unit, ok := strings.Cut(strings.TrimSpace(s), "/")
	if !ok {
		return 0, 0, fmt.Errorf("rate %q must look like 10/min", s)
	}
	count, err = strconv.Atoi(strings.TrimSpace(countStr))
	if err != nil || count <= 0 {
		return 0, 0, fmt.Errorf("rate %q has an invalid count", s)
	}
	switch strings.ToLower(strings.TrimSpace(unit)) {
	case "s", "sec", "second":
		windowSec = 1
	case "m", "min", "minute":
		windowSec = 60
	case "h", "hour":
		windowSec = 3600
	default:
		return 0, 0, fmt.Errorf("rate %q has an unknown unit %q", s, unit)
	}
	return count, windowSec, nil
}
